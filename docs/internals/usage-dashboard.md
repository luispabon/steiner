# Usage dashboard internals

User guide: [Subscription usage dashboard](../user/usage.md#usage-dashboard).

## Package and wiring

`internal/quota` imports only the standard library, `internal/fsatomic` (store writes), and `golang.org/x/sys/unix` (file locking). Callers pass in fetchers and observations. Provider fetchers are in `internal/provider/quota_*.go`, with `BuildQuotaAccounts` in `quota_registry.go`. The overlay is in `internal/tui/usage_overlay*.go`.

In `cmd/steiner`, `runtime_build.go` builds the service and store, and `primeQuota` registers configured accounts at startup. `MarkUsed` is called from the provider factory closure (`runtime_build_provider.go`), so every route built through it marks its alias used.

## Service

- `Fetcher.Fetch` returns a `Snapshot`. A `TimeoutFetcher` overrides the 10-second default timeout. `FetchOptions.AllowSpawn` is true for `RefreshAll` and false for `RefreshUsed`; only the Claude fetcher reads it.
- `Views` returns one row per registered account, sorted by display alias, which is the alphabetically first alias. Stored snapshots without a registration are never shown, but stay in the store. `Latest` is in-memory state; projections read the store, so they can lag the newest observation until the writer drains.
- `commit` does not take the store lock or write. It queues a `persistJob` for the writer goroutine, which appends snapshots one at a time in commit order (`internal/quota/service_persist.go`); the only store read on this path is the history load, which each commit retries until one succeeds. The queue holds 32 jobs; when it is full the oldest pending job is dropped and logged, so the writer always ends on the newest state. Persist failures and drops are logged after the service lock is released, and the in-memory state still updates. A successful append notifies `Updates` so projections rebuild from the new history.
- `Drain(ctx)` waits for the queue and any in-flight append to finish, or returns the `ctx` error. `closeRuntime` in `cmd/steiner` calls it with `quotaDrainTimeout` after the claude_subscription pool stops, then `Close`, so interactive, exec, and oneshot runs all flush before exit. Code that reads the store in the same process right after an observation must drain first. A blocked `Store.Append` cannot be cancelled: when the deadline expires the writer may stay blocked on the lock until the process exits, the queued snapshots are lost, and teardown reports a `session_health` warning. Observations arriving after a drain starts are still queued. `Drain` is safe to call repeatedly and concurrently.
- `Close` stops the writer goroutine. It is idempotent; jobs still queued are dropped and logged, an append in flight still finishes, and a later `Drain` returns without waiting. A nil service is a no-op, so teardown needs no guard.
- `commit` skips persistence only when the new state repeats the **last persisted** snapshot within an hour of that append. The baseline starts as the stored snapshot loaded on first use, restarts included, and moves on every write or file-level dedupe skip to the snapshot the store now holds, so a chain of small drifts cannot hide a real change. `sameState` compares reset times within `resetsAtTolerance` (five seconds): the Claude CLI repeats a reset with sub-second drift, and Codex derives `resets_at` from `resets_in_seconds` plus now, so latency and whole-second rounding add a second or two. A real reset moves reset times by hours.
- The in-process baseline is authoritative inside the dedupe window: if another process reverts an account to an older state, this process keeps skipping that observation until the hour since its last baseline write expires, so the reversion reaches the store late.

## Passive observations

- `claudeSubQuotaObservedGetUsage` wraps the Claude usage call. `NewCodexQuotaFetcher` reads Codex usage from the wham/usage endpoint, then the read-only rate-limit-reset-credits endpoint, and `parseCodexQuotaHeaders` derives snapshots from Codex HTTP response headers. `parseCodexUsageBody` takes the reset count from `rate_limit_reset_credits.available_count`; a count in the detail response wins when present. Detail credits with a known `status` other than `available` are ignored, and the detail request has its own three-second timeout. A failed detail request or decode is ignored and the usage snapshot stands with the count from wham/usage; that snapshot carries no detail expiries, so the overlay omits the expiry rows until the next successful read.
- `Observe` stamps a zero `FetchedAt` with the service clock. `mergePassive` overwrites windows with the same label and keeps the others. It keeps the existing provider type, plan, and credits when the observation has none, and replaces budgets when it has any. Reset-credit expiries follow the same rule; a count without expiries also clears the stored expiries, so a new count is never shown with stale ones, and an observation that carries neither keeps both. It takes the observation's time and source.
- A successful fetch replaces the latest snapshot and clears the error. A failed fetch keeps the snapshot and stores the error, truncated to 80 runes. Passive observations do not clear that error, so it can show beside newer data until the next successful fetch.

## Store

- `Append` creates the directory with mode `0o700`, opens `<path>.lock` (mode `0o600`, tightened on each append), and takes a blocking exclusive `flock`.
- Under the lock it reads the file, merges, prunes old snapshots, and writes through `fsatomic.WriteFile`: a synced temp file renamed over the data file. It skips the write when the newest stored snapshot for the account has the same state and was fetched less than an hour earlier, using the same `sameState` and `resetsAtTolerance` comparison as `commit`. Because every append re-reads the file, identical snapshots queued before the writer ran collapse into one stored entry.
- `Latest` and the history read in `Views` take no lock. Each sees the old or the new file, never a partial one.
- Locking is unix-only. Elsewhere `lockFile` returns an error, so `Append` writes nothing.
- A file that fails to decode makes `Append` fail, so history is never overwritten. `Views` treats an unreadable history as empty and logs the error.
- `Snapshot.ResetCreditsAvailable` is a pointer so nil can mean "no count reported", and it and `ResetCredits` carry `omitempty`; both are optional additions to store version 1. `UnexpiredResetCredits` drops zero or expired expiries, removes duplicate reset type and expiry pairs, sorts by expiry and then reset type, and keeps every unexpired entry. Fetchers and the overlay both call it; the overlay caps its own rows at two, so a stale head entry falls away without a fetch truncating the stored list.

## Projection

`ProjectWindow` and `ProjectBudget` in `internal/quota/projection.go` return a `Projection{OK, EmptyAt, BeforeReset}`; `OK` is false when nothing is forecast. Times come from the current snapshot's `FetchedAt`, not the wall clock. A window at or above full usage has no remaining capacity, so a projection that is `OK` has `EmptyAt` equal to the snapshot's `FetchedAt`; without a projection, `EmptyAt` is zero. `Views` fills `AccountView.WindowProjections` and `BudgetProjections` from these functions (`internal/quota/service_views.go`).

`ProjectWindow` returns early when there is no window at that index or the window has no reset time. For a Claude subscription five-hour window it forecasts from the window average instead of history. When `current.ProviderType` is `claudeSubscriptionProviderType` (`"claude_subscription"`) and the window's `Duration` equals `claudeSubscriptionWindowDuration` (five hours), and `current.FetchedAt` is before `ResetsAt`, `projectFromWindowStart` infers the window start as `ResetsAt - Duration` and treats the window as empty there. It extrapolates from zero to the current `UsedPercent` over the elapsed span, applying the same `projectionMinSpan` (15 minutes) and `projectionMinRise` (2 percentage points) thresholds. A sample at or after `ResetsAt` returns no projection at all, because it belongs to the next window. A sample at or before the inferred start, or an average that fails a threshold, falls through to the history path.

Otherwise the history path applies: `oldestMatch` finds the oldest stored sample for the same account and label within `projectionResetSlop` (one minute) of the same reset time, and `estimateEmpty` extends its usage to 100 percent across the span to the current sample. This is the only path for other providers, for the Claude subscription weekly windows, and for windows with a zero or unexpected `Duration`. `BeforeReset` is true when the resulting `EmptyAt` is strictly before `ResetsAt`.

`ProjectBudget` is unaffected by the window branch. It always uses `oldestMatch` with `estimateEmpty`, which requires a positive limit, a reset time, and a rise of at least 2 percent of the limit.

`usageAccountLines` in `internal/tui/usage_overlay_render.go` renders a trend row under each window through `appendWindowTrend`. When `usageAtLimit` reports that the window's displayed whole percentage is 100 or more, the row reads `trend: limit reached` in the error style, whether or not a projection exists. `usageAtLimit` rounds half to even, the rounding the row's `%3.0f` text uses, so a window showing `100%` always reads as exhausted. Otherwise `appendWindowTrend` drops an `empty by` row whose `EmptyAt` is not after `usageFrame.now`, because a past time is not a forecast, and defers to `appendTrend` for the remaining rows. Budgets render through `appendTrend` alone.

`appendResetCreditLines` renders the banked reset rows after credits. It renders nothing when the count is nil or zero; otherwise it shows a `resets` row with the count and one `reset N` row per entry from the first two of `UnexpiredResetCredits` at `usageFrame.now`, formatted as an exact UTC time and fitted to the frame width with `usageFit`. A credit that expires between views loads drops its row, the same way an expired forecast does.

## In-memory state

`Service` loads the latest snapshot per account from the store once, on first use. Afterwards the displayed value changes only through this process's fetches and observations. Other processes' writes reach the overlay only through projection history, so a value can stay stale until this process fetches that account.

## TUI wiring

- `openUsageOverlay` shows cached views and starts `RefreshAll` under a 30-second context. Views are read only in commands (`loadUsageViewsCmd`, `usageRunFinishedCmd`). `handleQuotaUpdateMsg` calls `Updates()`, a capacity-one channel whose notifications coalesce, and checks overlay state.
- `needsTicking` includes `IsOpen() && refreshing()`. `handleTickMsg` advances the spinner only while open and refreshing. Closing keys start no ticker.
- `withViews` caches `bodyCount` so scroll keys never render the body. `View` clamps the stored `scrollOffset` to the body it renders: an empty-by forecast or banked reset expiry that passes drops a row, so the cached count can exceed the body until the next views load.
- `usageRunFinishedCmd` runs on run-finished events. It returns nil when there is no service or the interval is not positive. Otherwise it calls `RefreshUsed` with that interval as the minimum snapshot age. `RefreshUsed` fetches only accounts whose alias the run marked through `MarkUsed`, and skips those whose latest snapshot is newer than the interval (`internal/quota/service_fetch.go`).
- `tui.quota_refresh_interval` (default `5m`) is validated by `validateTUIConfig`, which rejects negative values and accepts zero. `quotaTUIConfig` passes it to the TUI. Opening the dashboard and pressing `r` do not read it.
