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
