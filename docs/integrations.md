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

Each selected custom field is mandatory. Map it to an unconditional required check that actually covers it, preferably with required_tests. Unmapped fields require manual confirmation with `run accept RUN_ID --criterion jira:customfield_10456 --sha SHA --reason EVIDENCE`. The jira: prefix is reserved. Agents cannot change this mapping.

## Related work

Set `sources.related` to true to load the parent, subtasks and directional issue links one hop from the primary ticket. Use `max_related` (1–8, default 8), `related_projects` (additional project keys, empty by default) and `blocked_by` (inward or outward labels, default ["is blocked by"]). Configure localized labels explicitly. Unfinished blockers stop import. Other issues provide context only. Confluence discovery includes their descriptions.

The controller compares issue content and relationships, ignoring timestamp-only changes on enriched Jira records. Legacy profiles retain strict timestamps. Page versions still count. With refresh_sources the controller rebuilds the source set and preserves operator clarifications. Read-only roles can inspect long optional documents in their temporary artifacts folder. The author receives those documents inline. Inputs remain untrusted.

## Merge request feedback

Inside `gitlab` configure `reviewer_ids`, optional `watch_seconds` and the following object.

```json
{"feedback":{"mode":"suggest","debounce_seconds":120,"max_repair_rounds":4}}
```

Default commands mode requires the explicit SHA command. Suggest mode records feedback in review_notes and shows suggestions in the delivery panel without reopening the run, even for explicit commands. Trusted mode accepts authorized commands and narrowly recognized English or Russian repair requests. Use trusted mode only with reviewers permitted to trigger code changes. The classifier is heuristic. Questions, scope changes and ambiguous requests require manual review. No reply or resolution is posted.

Inline notes require the current head. An ordinary unpositioned request must have been created since the last delivered observation, otherwise it is advisory. Resolved threads, bot notes, stale positions and acknowledgements are ignored. New actionable notes are batched after the quiet period (trusted default 120 seconds). Each authorized note version is recorded once. Trusted mode defaults to four repair rounds. Further requests become suggestions. Use a new explicit command to clarify an ambiguous note.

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

SQLite records Jira URL, immutable issue ID and generation in the run creation transaction. Admission caps apply to scheduled work across projects, including queued CI waits and a UTC daily run count. The controller's global concurrency cap and repository reservations still apply. Use profile cost limits separately.

Create an empty intake.pause file in the controller data directory to stop admission and scheduled dispatch. Remove it to resume. In-flight work continues. Without --scheduler, scheduled queue entries remain parked. Interrupted workers retain their existing manual resume behavior. To repeat a finished task, add `"requeue":{"DEPLOY-123":1}` to its route and restart. Increase the number for each deliberate repeat. Removing the override cannot replay a claim.
