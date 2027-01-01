# graceful_shutdown

Trace termination from signal receipt to process exit. Identify when admission stops, how in-flight requests and jobs drain, and what cancels remaining work. Match deadlines to the deployment grace period. Close dependencies after their users exit. Check repeated shutdown requests, stuck workers, unfinished acknowledgments and recovery after forced termination.
