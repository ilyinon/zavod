# postgresql

Trace reads and writes through the same transaction handle. Check commit errors, rollback paths and affected row counts. Interleave two writers at the configured isolation level. Verify constraints and lock order. On serialization failure, retry the entire transaction only when external effects are safe to repeat.
