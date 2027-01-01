# Agent skills

- Write all SKILL.md instructions in concise English. Use imperative verbs and concrete checks. Keep one responsibility per skill and at most 80 words of body text.
- Use the directory name as the H1. Put examples, references and lengthy rationale in docs. Keep provider schemas, tool permissions and output language in the controller.
- Check version-sensitive advice against primary documentation and the target project's pinned versions. Avoid blanket rules and speculative findings.
- For each new topic, test one relevant and one unrelated input. Keep selection deterministic. Run `go test ./internal/review ./internal/run ./internal/provider` after edits.
