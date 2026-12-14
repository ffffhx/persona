# Switching personad and recovering short MCP disconnects

## Service guarantees

Use a running [Hub Edge](hub-restart.md) on Linux or macOS for continuous listener ownership. Edge keeps the public ports open while a single Hub slot owns state. A standby checks its configuration and database before Edge asks the old slot to release. Edge holds new connections during release and activation, then forwards them once the replacement is ready. The defaults are 60 seconds per held connection and 4,096 held connections. The switch can add latency. Standalone personad also drains on planned shutdown, but needs a separate listener owner for continuous acceptance.

On release, the Hub stops accepting connections and drains the HTTP servers concurrently. Active handlers keep their context, workers and manager links for up to four seconds. The Hub then closes WebSockets with going-away semantics, cancels request contexts and cleans up sessions, workers and database connections. The overall shutdown deadline (eight seconds by default) caps every step. Clients must reconnect WebSockets. Long requests, crashes, exhausted queues and client timeouts can still interrupt work. No new signal, second active writer or service-manager restart is required.

The Edge relay checks the buffered bytes again under the write lock after waiting for a new slot. Before any reply, Edge can forward an empty buffer, an unanswered TLS handshake or an eligible HTTP GET, HEAD or OPTIONS prefix to the replacement. Extra bytes following the headers, including a pipelined write, disqualify replay. A failed write may have taken effect. Check its outcome before submitting another.

## MCP delivery policy

A resident node waits in each caller's goroutine. The runtime host publishes its current peer and wakes waiters on attach or detach under one mutex. A stale disconnect cannot detach the replacement. The node rechecks session ownership and caller privileges on the replacement. A socket disconnect or caller cancellation stops waiting. There is no persistent queue.

| Evidence at the caller | Allowlisted query or runtime tool listing | Write, connector or unknown name |
| --- | --- | --- |
| Between Hub connections, local RPC explicitly refused before send (`ErrNotSent`, `ErrSuspended`), or socket unavailable before dispatch (`ErrNoNode`) | Wait and try again | Wait for a first delivery |
| Response lost, connection reset or other recognized transient failure after possible dispatch | Retry within budget | Report failure, outcome unknown |
| Application refusal, cancellation, deadline or unrecognized error | Return immediately | Return immediately |

The exact, case-sensitive list lives in [tool_retry.go](../../server/internal/proto/tool_retry.go). Examples include `todo_get` and `agents_list`. Creating or changing tasks, sending messages and `report_to_supervisor` have side effects. A remote “restarting” message cannot prove non-delivery. Local gate and attachment actions run once. The MCP bridge also understands specific legacy disconnect replies for queries.

The node allows ten seconds to start retries. Exponential backoff starts at 150 ms with 25% jitter and caps at 1.5 seconds. Reconnection wakes waiters immediately. The MCP bridge retains a 15-second socket redial window before delivery, shortened to ten seconds from its start on a retryable post-send failure. Each layer honors caller cancellation. These windows limit new attempts. A call already accepted can legitimately run longer.

## Operator procedure

Use a trusted, verified executable of the same program and architecture. Run as the service owner with the same Persona home and control socket. The installed target must be a regular executable at the absolute path reported by the serving slot. The helper supports a single binary. Use the package's own deployment flow for symlinked or multi-file releases. Check protocol and schema compatibility in both directions, back up the database and preserve any older rollback image elsewhere. Exclude concurrent deploys and self-updates.

From the repository root, substitute the installed path and a staged build. Record the current slot, PID, build and program. Dry run checks files and prints the plan without contacting Edge.

```sh
target="${PERSONA_HOME:-$HOME/.persona}/bin/personad"
candidate=/absolute/path/to/staged/personad
"$target" hub switch --status
scripts/deploy/hub-hot-upgrade.sh --target "$target" --binary "$candidate" --dry-run
scripts/deploy/hub-hot-upgrade.sh --target "$target" --binary "$candidate"
"$target" hub switch --status
```

The helper takes a directory lock, checks the serving path, stages both files on the target filesystem, replaces the backup at `$target.prev` and atomically renames the candidate into place. It runs `hub switch --binary "$target" --prev "$target.prev" --timeout 8m` and verifies changed status and the expected path. Confirm the intended build and new PID, check logs for shutdown timeouts and activation errors, then run a read-only MCP query from a connected client. Compare error rate and latency with the pre-switch baseline.

The departing slot follows its own version's shutdown rules. The new drain applies when a slot containing this code later exits. A resident Edge keeps its existing relay code until its own scheduled rollout. Deploy the updated node and MCP bridge separately through their normal release channels. Switching only the Hub does not update those processes.

## Rollback and interrupted switches

For a completed switch, verify the saved image and perform the inverse switch. This swaps the two files, so a second rollback would undo the first. Verify the old build, PID, logs and read-only query again. Binary rollback cannot undo schema or data changes.

```sh
scripts/deploy/hub-hot-upgrade.sh --target "$target" --rollback --dry-run
scripts/deploy/hub-hot-upgrade.sh --target "$target" --rollback
"$target" hub switch --status
```

* With no Edge, the helper refuses before changing the installation. A failed standby leaves the old slot serving. If activation fails after release, Edge attempts to start the previous image. A confirmed failure with the old slot serving restores the installed file.
* If the serving path ends in `.prev`, keep that file intact. After confirming the restored target matches it and Edge is idle, use `"$target" hub switch --binary "$target" --prev "$target.prev" --timeout 8m` to return to the normal path. Verify status again.
* A CLI timeout can leave Edge switching. An uncertain outcome leaves `$target.upgrade-lock` in place. Pause deployments, inspect Edge status and logs until the outcome is settled, and compare the installed file, backup and any staged files against the release checksums. Preserve both images. Reconcile the installed path with the serving build before moving the lock directory aside. If no slot serves, follow the site's outage recovery procedure.

## Local checks

```sh
bash -n scripts/deploy/hub-hot-upgrade.sh
python3 scripts/test/test_hub_hot_upgrade.py -v
cd server
go vet ./...
go test -race -count=1 -timeout=25m ./internal/{proto,hub,hubedge,hubcli,mcpserver,node,nodeclient,rpc}
```

The deployment tests run fake executables in temporary directories. Hub tests exercise a real HTTP server and a subprocess Edge switch. Node tests interrupt RPC for two seconds and count write deliveries when a reply is lost.
