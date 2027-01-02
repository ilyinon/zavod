# Task integrations

All new options are opt-in. Merge these fragments into a trusted local profile. Environment variables hold credentials. Limit Jira and Confluence reads to material approved for the configured models.

## Jira context

```json
{
  "sources": {
    "jira":{"url":"https://jira.example.org","edition":"dc","token_env":"JIRA_TOKEN"},
    "confluence":{"url":"https://wiki.example.org","edition":"dc","token_env":"WIKI_TOKEN"},
    "comments":true, "max_comments":50,
    "discover_confluence":true, "max_pages":10,
    "acceptance_fields":["customfield_10234","customfield_10456"],
    "acceptance_checks":{"customfield_10234":"unit"}
  },
  "refresh_sources":true
}
```

Use `run start --jira --key GO-42` with the usual repo, base and profile. The importer reads recent visible comments, remote links and absolute HTTPS links in Jira content. It resolves page IDs and legacy space/title links only on the configured Confluence origin and context path. It never follows links from page bodies or HTTP redirects. Explicit page_ids count toward the cap. Maximum 16 pages, 200 comments and 1 MiB total. A failed lookup stops import.

Each selected custom field is mandatory. A Jira Cloud ADF criterion requires visible text. With Confluence discovery enabled, the importer also checks the targets of embedded text links. Changing the linked page invalidates the imported snapshot even if the label stays the same. Empty paragraphs, whitespace and formatting alone fail import. Map it to an unconditional required check that actually covers it, preferably with required_tests. Unmapped fields require manual confirmation with `run accept RUN_ID --criterion jira:customfield_10456 --sha SHA --reason EVIDENCE`. The jira: prefix is reserved. Agents cannot change this mapping.

## Related work

Set `sources.related` to true to load the parent, subtasks and directional issue links one hop from the primary ticket. Use `max_related` (1–8, default 8), `related_projects` (additional project keys, empty by default) and `blocked_by` (inward or outward labels, default ["is blocked by"]). Configure localized labels explicitly. Unfinished blockers stop import. A blocker outside the allowed projects stops import with `dependency_unverified` before any request to that project. Other out-of-scope links are ignored. Other issues provide context only. Confluence discovery includes their descriptions.

The controller rechecks imported requirements before removing Draft and after final CI verification. A change invalidates delivery and restores Draft if needed. The controller compares issue content and relationships, ignoring timestamp-only changes on enriched Jira records. Legacy profiles retain strict timestamps. Page versions still count. With discovery enabled, each acceptance field also retains its ordered Confluence page IDs. Changing a link invalidates the criterion even when both pages are already pinned. With refresh_sources the controller rebuilds the source set and preserves operator clarifications. Read-only roles can inspect long optional documents in their temporary artifacts folder. The author receives those documents inline. Inputs remain untrusted.

## Merge request feedback

Inside `gitlab` configure `reviewer_ids`, optional `watch_seconds` and the following object.

```json
{"feedback":{"mode":"suggest","debounce_seconds":120,"max_repair_rounds":4}}
```

Default commands mode requires the explicit SHA command. Suggest mode records feedback in review_notes and shows suggestions in the delivery panel without reopening the run, even for explicit commands. Trusted mode accepts authorized commands and narrowly recognized English or Russian repair requests. Use trusted mode only with reviewers permitted to trigger code changes. The classifier is heuristic. Questions, scope changes and ambiguous requests require manual review. No reply or resolution is posted.

Inline notes require the current head. An ordinary unpositioned request must have been created since the first verified delivery of the current head, otherwise it is advisory. Resolved threads, bot notes, stale positions and acknowledgements are ignored. New actionable notes are batched after the quiet period (trusted default 120 seconds). Each authorized note version is recorded once. Trusted mode defaults to four repair rounds. Further requests become suggestions. Use a new explicit command to clarify an ambiguous note.

For a standalone delivery, the controller saves an accepted repair and its Draft request together. It verifies the reviewed head and confirms Draft before starting the repair. A failed Draft update remains pending across restarts. Retrying the same feedback operation ID does not duplicate the note. Suggestions do not change Draft.

Read-only refresh preserves the delivery timestamp. Actionable notes stay pending through implementation, independent review and CI. An unchanged tree relative to the requested head requires clarification. The adjudicator must record a decision with current source or diff references for each request version. An unmet request remains blocking even in standard mode. Ambiguous requests require clarification. Only verified delivery clears local pending flags. GitLab threads remain open.

Suggestions are recorded in groups of 16. Before a repair changes the source SHA, the controller collects up to 128 notes from one snapshot. Larger discussions first drain in groups of 16 for manual review. Individual comments above 8 KiB and requests exceeding the 128 KiB repair text budget require manual review.

With reviewer IDs configured, the controller also reads current discussions before removing Draft and before committing delivery. A late repair request is saved before Draft restoration. It holds delivery and returns provisional Ready MRs to Draft. In a Workspace the affected component reenters implementation and the group repeats its joint checks.

When a publication check finds new review requests, the controller stages the redacted batch in `runs/<run-id>/feedback-inbox.json` before updating SQLite. Keep the run directory with the database during backup and recovery. After a restart the next publication check replays only missing note versions for the same review and SHA. A damaged or mismatched batch blocks delivery.

With reviewer IDs configured, each delivery schedules one final discussion read even when `watch_seconds` is zero. The request survives a restart, honors the quiet period and stops after three read failures. Only periodic polling or a manual check picks up comments arriving after that read.

Before replacing an MR head, the controller confirms Draft and reads discussions again against the prior SHA. New actionable versions reopen implementation with the outstanding requests. A quiet period postpones the push. GitLab cannot atomically lock discussions with a Git push. A comment arriving after the final read can still require a new command against the updated SHA.

Cancelling a provisional Ready change blocks resume until the controller confirms Draft. Retry the same cancellation operation ID to reconcile immediately. The controller also checks stopped runs every five seconds and on startup. After confirmation, the saved receipt contains the revision to use for resume. If the exact reviewed MR already merged, cancellation preserves pending feedback and blocks resume. Move the remaining work to a new task.

## JQL queue

Launch the controller with `./bin/reviewloop serve --scheduler /work/intake.json`. Only a local administrator-supplied file can enable polling. Start with a dedicated label and publication off.

```json
{
  "poll_seconds":120,
  "max_active_runs":2,
  "max_queued_runs":10,
  "max_daily_runs":15,
  "auto_publish":false,
  "projects":[{
    "jql":"project = DEPLOY AND labels = zavod AND resolution IS EMPTY ORDER BY priority DESC, created ASC",
    "repo":"/work/service",
    "base":"main",
    "profile":"profiles/service.json"
  }]
}
```

Paths to profiles are relative to the scheduler file. Use a trusted checkout and keep its base ref up to date. Restrict who may submit tasks matching the JQL. The scheduler uses the configured Jira account, so currentUser() means that account. Queries must fit in 100 pages. Cloud uses cursor pagination, Data Center uses offsets. Rate limits defer polling. Narrow broad queries and avoid overlapping routes. First matching route wins.

A failed issue import, changed identity or invalid write route defers that issue for one polling interval. SQLite stores a reason code and retry time in `intake_failures` per route and issue. Other issues can proceed without consuming quota for the deferred issue. Rate limits and capacity still stop the scan.

SQLite records Jira URL, immutable issue ID and generation in the run creation transaction. Manual and scheduled imports share an active issue check across repositories. The scheduler skips successful manual runs unless the route specifies a requeue generation. Admission caps apply to scheduled work across projects, including queued CI waits and a UTC daily run count. The controller's global concurrency cap and repository reservations still apply. Use profile cost limits separately.

Create an empty intake.pause file in the controller data directory to stop admission and scheduled dispatch. Remove it to resume. In-flight work continues. Without --scheduler, scheduled queue entries remain parked. Interrupted workers retain their existing manual resume behavior. To repeat a finished task, add `"requeue":{"DEPLOY-123":1}` to its route and restart. Increase the number for each deliberate repeat. Removing the override cannot replay a claim.

## Jira writes

Only the newest admitted run for a Jira URL and immutable issue ID can start a workflow transition. This includes manual imports and explicit requeues. A newer run supersedes old In Progress, Review and Done requests even if the newer run is later cancelled. Superseded transitions appear as skipped with the reason `newer issue run`. A POST already committed for dispatch cannot be recalled.

Three independent switches are required. Load trusted routes with `serve --jira-writes /work/routes.json`, set `sources.writeback` to true in the run profile and enable GitLab publication with `--publish`, `run publish` or scheduler `auto_publish`. Local-only runs do not queue writes. The In Progress transition is emitted when entering implementation with publication enabled. Publishing a completed local run later does not replay an earlier state.

Use a separate Jira service account with access only to the intended projects, transitions, external links and comments. The route's Jira URL and edition must match the reader and its token variable must differ. For Cloud set email_env as well. Store the file outside the target repository. Use status IDs from your own Jira workflow.

```json
[
  {
    "project":"DEPLOY",
    "jira":{"url":"https://jira.example.org","edition":"dc","token_env":"JIRA_WRITE_TOKEN"},
    "gitlab_url":"https://gitlab.example.org",
    "gitlab_project_id":42,
    "in_progress":{"from":["1"],"to":"3"},
    "review":{"from":["3"],"to":"10010"},
    "link_mr":true,
    "clarification_comment":false
  }
]
```

All effects are optional. To opt into closure after a verified external merge add `"done":{"from":["10010"],"to":"10011"}`. A closed, unmerged MR does not qualify. If several transitions reach the same status, set transition_id. Configure fields only for known required inputs, for example `"fields":{"resolution":{"id":"1"}}`. Test each workflow on a disposable issue first.

The controller verifies the issue ID before writing and stores intentions alongside the run in SQLite. A single background worker publishes a stable remote link for the Draft MR, requests Review after verified delivery, and checks the matching GitLab MR before Done. Clarification messages contain a run identifier and a generic notice only. Only standalone controller notices are filtered on reimport. Quoted replies remain visible. Before requesting Review the worker rechecks the MR identity, head, Draft flag and merge status. An open Draft defers the transition. The worker does not merge, approve or deploy.

Inspect delivery with `./bin/reviewloop run jira-outbox RUN_ID`. Confirmed operations were read back. Resume reactivates applicable superseded events, preserving POST intent and confirmed outcomes. A refresh or revalidation of the same candidate defers transitions until its delivery evidence returns. After an MR closes without merging, the worker checks it again every 30 minutes. Refreshing the same verified head also wakes existing Review and Done events, including events skipped by older versions on closure. The worker checks the MR and SHA again before writing to Jira. Confirmed operations stay confirmed. A confirmed external merge still requires matching the MR and SHA. Pending operations wait for a dependency, a poll or a bounded retry. Skipped operations were disabled or superseded. Attention requires checking the remote state and completing the action manually. After an ambiguous POST, comments and transitions are only read back, never blindly posted again. A crash after persisting intent but before sending may need manual recovery. Links use a stable globalId. GitLab delivery and Jira delivery are tracked separately.

Stop the writer by restarting without --jira-writes. Remove writeback from new profiles too. Existing pending operations require the original route configuration to resume. Removing an option does not undo remote changes. Before upgrading, stop the controller and back up its data directory. Roll back with the prior binary and matching backup, then reconcile any remote actions.
