# sandboxd — Standalone Multi-Tenant Workspace & Shell Sandbox Engine

`sandboxd` is a standalone, pure-Go (`CGO_ENABLED=0`, zero external dependencies) multi-tenant workspace storage and on-demand Shell sandbox engine for [FireCortex](../docs/AGENT_RUNTIME.md).

It decouples **zero-sandbox-cost persistent workspace file operations** from **ephemeral, network-isolated shell execution** so a single 32-core / 128 GB host can serve 10,000+ users and 300–500 peak concurrent conversations with strong multi-tenant isolation.

---

## Architecture & Security Invariants

1. **Zero-Sandbox-Cost Workspace FS (`internal/fs`)**
   - Every host-side file read, write, list, move, delete, search, workdir check, and artifact diff operates strictly through Go stdlib `os.OpenRoot` (`openat2(RESOLVE_IN_ROOT)` on Linux / fd-stepped `O_NOFOLLOW` on macOS/BSD), immune to symlink escapes (`ln -s /etc/shadow /workspace/leak.txt`) and `../` path traversal.
   - Enforces hard **byte + inode** per-user quotas (default `2 GiB` + `20,000 inodes`) via a pluggable Linux **XFS / ext4 Project Quota** syscall adapter (`FS_IOC_FSSETXATTR` + `quotactl`, pure Go) combined with an atomic logical byte + inode hard enforcer fallback on unsupported filesystems and macOS.
2. **Pluggable Sandbox Drivers (`internal/runtime`)**
   - **`gvisor` (default production driver):** `containerd` + `runsc` OCI execution enforcing:
     - `--network=none` + isolated network namespace (zero host NICs / DNS / egress)
     - Read-only rootfs (`root.readonly = true`)
     - Size + inode capped `tmpfs` `/tmp` (`size=256m,nr_inodes=4096,nosuid,nodev,mode=1777`)
     - `cgroups v2` 4D limits (`cpu.max`, `memory.max`, `memory.swap.max=0`, `pids.max=64..128`, `io.max`)
     - Fixed non-root UID/GID (`1000:1000`), `cap-drop=ALL`, `noNewPrivileges=true`
     - Masked and read-only `/proc` & `/sys` paths
     - Bind-mounts **only** the tenant's `/workspace` directory
     - Optional disabled-by-default Unix socket read-only package mirror proxy (`--mirror-proxy-socket`)
   - **`nsjail`:** Linux alternative driver with Kafel seccomp-bpf policy blocking `io_uring_*`, `bpf`, `userfaultfd`, `ptrace`, `process_vm_*`, `mount`, and kernel module syscalls alongside `cgroups v2`.
   - **`dev-local`:** Explicit opt-in driver for macOS/Linux local development and CI testing without `containerd`. Validates workdirs via `os.OpenRoot`, scrubs host secrets from the environment, applies POSIX soft `ulimit` guards, caps stdout/stderr, and kills the entire process group (`SIGKILL`) on timeout or cancellation.
3. **Pool Scheduler State Machine (`internal/scheduler`)**
   - `Warm` background pre-warm pool -> `Active` fast claim & `(userId, sessionId)` session reuse -> `Idle` -> `Reclaimed` via Idle TTL or global-capacity LRU eviction.
   - Fair scheduling: at most **1 active sandbox per user** simultaneously, plus a bounded wait queue (`--max-queue`, `--queue-timeout`).
   - Pre/post workspace snapshot diffing for `changedArtifacts` (`created` / `modified` / `deleted`) and real-time SSE streaming with client-disconnect `SIGKILL`.
4. **Structured JSON Audit Logging (`internal/audit`)**
   - Emits newline-delimited JSON events for leases, commands, exit codes, OOM kills, timeouts, quota rejections, and symlink escape attempts correlated by `user_id`, `conversation_id`, and `request_id`.

---

## Building

```bash
cd sandboxd
CGO_ENABLED=0 go build -o bin/sandboxd ./cmd/sandboxd
```

Build the read-only sandbox base image for production (`gvisor` / `containerd`):

```bash
docker build -f sandboxd/Dockerfile.sandbox-base -t firecortex/sandbox-base:latest sandboxd/
```

---

## Running

### Local Development / CI (`dev-local` over Unix socket)

```bash
./bin/sandboxd \
  --listen unix:///tmp/sandboxd.sock \
  --data-dir /tmp/sandboxd-data \
  --runtime dev-local \
  --warm-pool 2 \
  --max-sandboxes 8 \
  --auth-token dev-secret
```

### Production (`gvisor` + containerd + HTTPS/mTLS)

```bash
./bin/sandboxd \
  --listen https://0.0.0.0:9443 \
  --tls-cert /etc/sandboxd/server.crt \
  --tls-key /etc/sandboxd/server.key \
  --tls-client-ca /etc/sandboxd/client-ca.crt \
  --auth-token "$SANDBOXD_AUTH_TOKEN" \
  --data-dir /var/lib/sandboxd \
  --runtime gvisor \
  --warm-pool 8 \
  --max-sandboxes 60 \
  --max-queue 100 \
  --idle-ttl 3m \
  --max-bytes-per-user 2147483648 \
  --max-inodes-per-user 20000 \
  --default-timeout 60s
```

### CLI Flags

| Flag | Default | Description |
| --- | --- | --- |
| `--listen` | `unix:///run/sandboxd/sandboxd.sock` | Unix socket (`unix:///...`) or TCP (`host:port`, `http://...`, `https://...`) |
| `--tls-cert` / `--tls-key` | `""` | Server TLS certificate & private key PEM paths |
| `--tls-client-ca` | `""` | Client CA PEM path enabling mutual TLS (mTLS) |
| `--auth-token` | `""` (`SANDBOXD_AUTH_TOKEN`) | Optional `Authorization: Bearer <token>` required on `/v1/*` |
| `--data-dir` | `/var/lib/sandboxd` | Root directory for persistent workspaces (`workspaces/<userID>`) and runtime state |
| `--runtime` | `gvisor` | Runtime driver: `gvisor`, `nsjail`, or `dev-local` |
| `--warm-pool` | `5` | Target count of pre-warmed unassigned sandboxes |
| `--max-sandboxes` | `60` | Global max bound sandboxes (`active + idle`) |
| `--max-queue` | `100` | Maximum bounded wait queue depth |
| `--idle-ttl` | `3m` | Idle TTL before automatic reclamation |
| `--max-bytes-per-user` | `2147483648` (2 GiB) | Per-user hard byte quota |
| `--max-inodes-per-user` | `20000` | Per-user hard inode quota |
| `--default-timeout` | `60s` | Default hard command execution timeout |
| `--mirror-proxy-socket` | `""` | Optional host Unix socket for read-only mirror proxy (disabled by default) |

---

## Wire Contract v1

All `/v1/*` routes enforce `Authorization: Bearer <token>` when `--auth-token` is configured.
Errors use `{"error":{"code":"<snake_case>","message":"<detail>"}}` with HTTP `507` (quota exceeded), `403` (symlink/path escape), `429` (queue full), and `503` (queue/capacity timeout).

- `GET /healthz` -> `{"status":"ok"}`
- `GET /v1/stats` -> pool, disk/memory watermark, and counters snapshot
- `GET /v1/workspaces/{userID}/entries?path=&depth=`
- `GET /v1/workspaces/{userID}/file?path=&offset=&limit=`
- `PUT /v1/workspaces/{userID}/file`
- `DELETE /v1/workspaces/{userID}/entry?path=&recursive=`
- `POST /v1/workspaces/{userID}/move`
- `GET /v1/workspaces/{userID}/search?query=&glob=&maxResults=`
- `GET /v1/workspaces/{userID}/quota`
- `POST /v1/sandboxes/exec`
- `POST /v1/sandboxes/exec/stream` (`text/event-stream`: `started`, `stdout`, `stderr`, `result`, `error`; closing request cancels/SIGKILLs the command)
- `POST /v1/sandboxes/release`

---

## Testing, Red-Team & Load Benchmarking

```bash
cd sandboxd
CGO_ENABLED=0 go build ./...
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test -count=1 ./...
go test -race -count=1 ./test/redteam ./test/bench

# Run automated adversarial red-team suite (embedded dev-local or live --endpoint)
CGO_ENABLED=0 go run ./cmd/sandboxd-redteam
CGO_ENABLED=0 go run ./cmd/sandboxd-redteam --endpoint unix:///run/sandboxd/sandboxd.sock --auth-token "$SANDBOXD_AUTH_TOKEN" --format json

# Run 300-concurrent conversation load benchmark (20% shell / 80% workspace FS)
CGO_ENABLED=0 go run ./cmd/sandboxd-bench -conversations 300 -shell-ratio 0.20 -rounds 2 -max-sandboxes 40 -warm-pool 8
```

For production systemd installation ([`deploy/sandboxd.service`](../deploy/sandboxd.service)), XFS Project Quota setup, `gVisor`/`containerd` configuration, monitoring thresholds, and disaster recovery, see [docs/AGENT_RUNTIME_RUNBOOK.md](../docs/AGENT_RUNTIME_RUNBOOK.md).
