# Collector downtime and lost usage events leave no record

- found: 2026-11-30, plan: usage-export-to-external-billing, phase: planning
- severity: minor
- area: apps/manager-server/internal/collector/collector.go

Manager Server cannot tell "no traffic in this hour" from "events of this hour were lost". CLIProxyAPI keeps usage events in an in-memory queue for a limited time (`redis-usage-queue-retention-seconds`, 60 s by default); events the collector did not pop in time are gone. The collector's `Status` (`collector.go:22-34`: `LastConsumedAt`, `LastInsertedAt`, `LastError`) lives in memory only and is reset on restart, so nothing durable records when the collector was down, how long a poll gap lasted, or that Manager Server itself was stopped.

This matters once usage is exported for billing: an hour with lost events is uploaded as a smaller or empty hour, and the receiver bills it as if it were complete. The receiving side already tracks the same gap from its end (`docs/backlog/gateway-usage-loss-detection.md` in the receiver's repository) and asks for a signal from the proxy side.

Suggested direction: persist collection gaps in a small table (gap start, gap end, cause: process restart, poll error, queue overflow), written when the collector resumes after a pause longer than the CPA queue retention and on startup from the last persisted consume time. Expose the gaps in the collector status and let the usage exporter mark the affected hour buckets, once the upload contract has a field for it (today its body is strict and rejects unknown fields).
