# go_fuzzing

Choose a deterministic property at a parser, decoder or validation boundary. Seed valid inputs, boundary values and a known failure. Check invariants such as stable round trips or rejection without panic. Bound resource use and isolate each invocation from shared state. Preserve minimized failures as ordinary regression cases. Distinguish seed execution from a fuzzing campaign.
