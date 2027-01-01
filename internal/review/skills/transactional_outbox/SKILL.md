# transactional_outbox

Verify that the business update and outbox record share a transaction. Trace relay ownership, retries and cleanup. Simulate a crash after publication but before acknowledgment. Check stable event IDs, consumer deduplication, ordering requirements and poison event handling. Show how a stranded record becomes visible and recoverable without losing or duplicating the business effect.
