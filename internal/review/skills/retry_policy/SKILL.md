# retry_policy

Enumerate retry layers from caller to downstream service. Calculate worst-case attempts and elapsed time against the caller's deadline. Check cancellation, transient error classification, capped backoff and jitter. Account for ambiguous outcomes after a write. Require safe repetition or reconciliation before retrying. Verify exhaustion and recovery without amplifying load.
