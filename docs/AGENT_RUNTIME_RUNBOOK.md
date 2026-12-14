# FireCortex Agent Runtime — Production Operator & Security Runbook

This runbook covers production deployment, Linux host hardening, capacity sizing, external `<org>-ai-integration` setup, observability, pre-go-live adversarial verification, and disaster recovery for the FireCortex Cloud Agent Runtime (`FireCortex` + `sandboxd`).

For architecture rationale and security invariants, see [docs/AGENT_RUNTIME.md](./AGENT_RUNTIME.md) and [sandboxd/README.md](../sandboxd/README.md).

---

## 1. Deployment Topology & 32C / 128 GB Sizing Model

FireCortex decouples **thinking** (Go goroutines + PostgreSQL/Redis), **persistent workspace I/O** (`sandboxd` Workspace FS Service, zero sandbox overhead), and **ephemeral Shell execution** (`sandboxd` Warm Pool + `gVisor (runsc)` / `containerd`, `--network=none`).

### 1.1 Reference Resource Budget (10,000+ Users, 100–300 Peak Concurrent Conversations)

Assuming 15%–25% of peak concurrent conversations actively execute shell commands at any instant (`docs/AGENT_RUNTIME.md §6.1`):

| Component | CPU Budget | RAM Budget | Disk / IOPS | Target Capacity |
| --- | --- | --- | --- | --- |
| PostgreSQL (`pgvector`) + Redis | 4 vCPU | 12–16 GB | NVMe SSD (separate data volume recommended) | 10,000+ users, Trajectory events, embeddings, Pub/Sub |
| FireCortex single binary | 4 vCPU | 4–8 GB | Minimal (local `./storage` or S3) | 300–500 concurrent SSE streams, auth, routing, MCP |
| External `<org>-ai-integration` (OIDC Bridge + internal MCP) | 2 vCPU | 2–4 GB | Minimal | Stateless SSO-to-OIDC translation + internal data queries |
| Host OS & Page Cache reserve | 2 vCPU | 16 GB | Root volume | Prevents I/O jitter and OOM cascades |
| **`sandboxd` on-demand pool** | **20 vCPU** | **84–94 GB** | **Dedicated XFS `prjquota` NVMe volume** | **60–120 concurrent sandboxes** (avg RSS 300–500 MB, hard cap 1–1.5 GB) |

### 1.2 Single-Host vs. Split-Host Transport

- **Single-Host (Default, Lowest Latency):** FireCortex connects to `sandboxd` over a permission-restricted Unix Domain Socket (`unix:///run/sandboxd/sandboxd.sock`, mode `0660`, `sandboxd:firecortex`) with a Bearer token (`SANDBOXD_AUTH_TOKEN`).
- **Split-Host (Horizontal Isolation):** Run `sandboxd` on a dedicated sandbox host listening on `https://0.0.0.0:9443` with mutual TLS (`--tls-cert`, `--tls-key`, `--tls-client-ca`) AND `--auth-token`. Point FireCortex's `agent_runtime.sandboxd_endpoint` at `https://<sandbox-host>:9443` with `sandboxd_tls_ca_file`, `sandboxd_tls_cert_file`, and `sandboxd_tls_key_file`.

### 1.3 Recommended Linux Host Sysctl Tuning

Apply on the `sandboxd` host (e.g., `/etc/sysctl.d/99-firecortex-sandboxd.conf`):

```ini
fs.file-max = 2097152
fs.inotify.max_user_instances = 8192
fs.inotify.max_user_watches = 524288
net.core.somaxconn = 4096
vm.swappiness = 1
```

Reload with `sudo sysctl --system`.

---

## 2. Host Setup: XFS Project Quota, `gVisor (runsc)`, `containerd`, and `cgroups v2`

### 2.1 Verify Linux `cgroups v2` Unified Hierarchy

`sandboxd` enforces four-dimensional `cgroups v2` limits (`cpu.max`, `memory.max`, `memory.swap.max=0`, `pids.max=64..128`, `io.max`). Confirm the host runs unified cgroups v2 with all four controllers enabled:

```bash
stat -fc %T /sys/fs/cgroup
# Expected: cgroup2fs

cat /sys/fs/cgroup/cgroup.controllers
# Expected to include: cpu memory pids io
```

If `/sys/fs/cgroup` is not `cgroup2fs`, enable `systemd.unified_cgroup_hierarchy=1` in your kernel boot parameters and reboot.

### 2.2 Dedicated XFS Volume with Project Quota (`prjquota`)

Per-user hard byte and inode quotas prevent `yes > fill.txt` or million-empty-file inode bombs from taking down the host. Mount `/var/lib/sandboxd` on a dedicated XFS filesystem with `prjquota`:

```bash
# 1. Format a dedicated NVMe partition or LVM logical volume (example: /dev/nvme1n1p1)
sudo mkfs.xfs -f -n ftype=1 /dev/nvme1n1p1

# 2. Add persistent fstab entry with project quota enabled
UUID=$(sudo blkid -s UUID -o value /dev/nvme1n1p1)
echo "UUID=${UUID} /var/lib/sandboxd xfs defaults,noatime,prjquota 0 2" | sudo tee -a /etc/fstab

# 3. Mount and verify project quota enforcement is active
sudo mkdir -p /var/lib/sandboxd
sudo mount /var/lib/sandboxd
sudo xfs_quota -x -c 'state' /var/lib/sandboxd
# Confirm "Project quota state: Accounting: ON / Enforcement: ON"
```

> **ext4 alternative:** If using ext4 instead of XFS, enable project quotas on an unmounted device via `sudo tune2fs -O project,quota /dev/<dev>` and mount with `prjquota`. `sandboxd` automatically detects supported kernel project quota backends and also runs an atomic logical `os.OpenRoot` byte+inode enforcer as defense-in-depth.

### 2.3 Install `gVisor (runsc)` and Configure `containerd`

Install `runsc` and `containerd-shim-runsc-v1` (following the official gVisor release instructions for your architecture):

```bash
ARCH=$(uname -m)
URL="https://storage.googleapis.com/gvisor/releases/release/latest/${ARCH}"
curl -fsSL "${URL}/runsc" -o /tmp/runsc
curl -fsSL "${URL}/runsc.sha512" -o /tmp/runsc.sha512
curl -fsSL "${URL}/containerd-shim-runsc-v1" -o /tmp/containerd-shim-runsc-v1
curl -fsSL "${URL}/containerd-shim-runsc-v1.sha512" -o /tmp/containerd-shim-runsc-v1.sha512
(cd /tmp && sha512sum -c runsc.sha512 -c containerd-shim-runsc-v1.sha512)
sudo install -m 0755 /tmp/runsc /usr/local/bin/runsc
sudo install -m 0755 /tmp/containerd-shim-runsc-v1 /usr/local/bin/containerd-shim-runsc-v1
runsc --version
```

Configure `/etc/containerd/config.toml` so `io.containerd.runsc.v1` is registered with `SystemdCgroup = true`:

```toml
version = 2

[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runsc]
  runtime_type = "io.containerd.runsc.v1"
  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runsc.options]
    TypeUrl = "io.containerd.runsc.v1.options"
    ConfigPath = "/etc/containerd/runsc.toml"
```

Create `/etc/containerd/runsc.toml` enforcing `--network=none` and `systrap` platform by default:

```toml
[runsc_config]
  network = "none"
  platform = "systrap"
```

Restart `containerd`:

```bash
sudo systemctl restart containerd
```

### 2.4 Build and Import the Read-Only Sandbox Base Image

Build the pre-baked read-only sandbox base image (`Python`, scientific stack, `Node.js`, `GCC/G++`, `Pandoc`, CLI tools) and import it into `containerd`'s `sandboxd` namespace:

```bash
docker build -f sandboxd/Dockerfile.sandbox-base -t firecortex/sandbox-base:latest sandboxd/
docker save firecortex/sandbox-base:latest | sudo ctr --namespace sandboxd images import -
sudo ctr --namespace sandboxd images ls
```

### 2.5 Build and Install `sandboxd` with systemd

```bash
# Build pure-Go static binary (CGO_ENABLED=0)
cd sandboxd
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o ../dist/sandboxd ./cmd/sandboxd
cd ..

# Create dedicated system user sharing the `firecortex` group
sudo useradd --system --home-dir /var/lib/sandboxd --shell /usr/sbin/nologin --gid firecortex sandboxd
sudo install -d -o root -g root -m 0755 /opt/sandboxd
sudo install -m 0755 dist/sandboxd /opt/sandboxd/sandboxd
sudo install -d -o sandboxd -g firecortex -m 0750 /var/lib/sandboxd /var/log/sandboxd
sudo install -d -o root -g root -m 0750 /etc/sandboxd

# Generate shared auth token between FireCortex and sandboxd
TOKEN=$(openssl rand -hex 32)
printf 'SANDBOXD_AUTH_TOKEN=%s\n' "${TOKEN}" | sudo tee /etc/sandboxd/sandboxd.env >/dev/null
sudo chown root:firecortex /etc/sandboxd/sandboxd.env
sudo chmod 0640 /etc/sandboxd/sandboxd.env

# Install and enable the hardened systemd unit
sudo cp deploy/sandboxd.service /etc/systemd/system/sandboxd.service
sudo systemctl daemon-reload
sudo systemctl enable --now sandboxd

# Verify health and live pool stats over the Unix socket
sudo -u firecortex curl --unix-socket /run/sandboxd/sandboxd.sock http://sandboxd.local/healthz
sudo -u firecortex curl --unix-socket /run/sandboxd/sandboxd.sock \
  -H "Authorization: Bearer ${TOKEN}" \
  http://sandboxd.local/v1/stats
```

> **FireCortex systemd note:** When FireCortex runs under `deploy/firecortex.service` (`ProtectSystem=strict`), add `/run/sandboxd` to `ReadWritePaths` in `/etc/systemd/system/firecortex.service` (or a drop-in override via `sudo systemctl edit firecortex`) so FireCortex can connect to `/run/sandboxd/sandboxd.sock`.

---

## 3. FireCortex `config.json` & Security Setup

### 3.1 Generate an Ed25519 Keypair for MCP User Assertions

For `signed_jwt` (EdDSA) user assertions to trusted internal MCP servers, generate a 32-byte base64 Ed25519 seed (or PKCS#8 PEM):

```bash
# Option A: 32-byte random seed (base64, accepted directly by FireCortex)
openssl rand -base64 32

# Option B: Standard PKCS#8 Ed25519 PEM
openssl genpkey -algorithm ED25519 -out /etc/firecortex/mcp-assertion-ed25519.pem
chmod 0600 /etc/firecortex/mcp-assertion-ed25519.pem
```

### 3.2 Configure `config.json`

Update the `security` and `agent_runtime` blocks in FireCortex's `config.json`:

```json
{
  "security": {
    "mcp_user_context_secret": "",
    "mcp_user_assertion_ed25519_private_key": "<base64-seed-or-pkcs8-pem>",
    "mcp_user_assertion_ttl_seconds": 60
  },
  "agent_runtime": {
    "enabled": true,
    "sandboxd_endpoint": "unix:///run/sandboxd/sandboxd.sock",
    "sandboxd_auth_token": "<same-token-as-SANDBOXD_AUTH_TOKEN>",
    "sandboxd_tls_ca_file": "",
    "sandboxd_tls_cert_file": "",
    "sandboxd_tls_key_file": "",
    "max_steps": 20,
    "default_command_timeout_seconds": 60,
    "hitl_timeout_seconds": 300
  }
}
```

Equivalent environment variable overrides (`environment > config.json > template`):

| Config Field | Environment Variable | Purpose |
| --- | --- | --- |
| `security.mcp_user_assertion_ed25519_private_key` | `MCP_USER_ASSERTION_ED25519_PRIVATE_KEY` | Ed25519 private key (PKCS#8 PEM or base64 32-byte seed) for EdDSA MCP assertions |
| `security.mcp_user_assertion_ttl_seconds` | `MCP_USER_ASSERTION_TTL_SECONDS` | Short-lived JWT TTL in seconds (default `60`, max `3600`) |
| `security.mcp_user_context_secret` | `MCP_USER_CONTEXT_SECRET` | Optional HS256 fallback secret when Ed25519 is not configured |
| `agent_runtime.enabled` | `AGENT_RUNTIME_ENABLED` | Master switch for Agent Runtime & Workspace (`agentWorkspace` capability) |
| `agent_runtime.sandboxd_endpoint` | `AGENT_RUNTIME_SANDBOXD_ENDPOINT` | `unix:///...`, `http://...`, or `https://...` endpoint of `sandboxd` |
| `agent_runtime.sandboxd_auth_token` | `AGENT_RUNTIME_SANDBOXD_AUTH_TOKEN` | Bearer token matching `sandboxd --auth-token` / `SANDBOXD_AUTH_TOKEN` |
| `agent_runtime.sandboxd_tls_ca_file` | `AGENT_RUNTIME_SANDBOXD_TLS_CA_FILE` | CA certificate PEM for remote `https://` `sandboxd` |
| `agent_runtime.sandboxd_tls_cert_file` | `AGENT_RUNTIME_SANDBOXD_TLS_CERT_FILE` | Client certificate PEM for remote mTLS `sandboxd` |
| `agent_runtime.sandboxd_tls_key_file` | `AGENT_RUNTIME_SANDBOXD_TLS_KEY_FILE` | Client private key PEM for remote mTLS `sandboxd` |
| `agent_runtime.max_steps` | `AGENT_RUNTIME_MAX_STEPS` | Default maximum planning/tool-calling steps per run |
| `agent_runtime.default_command_timeout_seconds` | `AGENT_RUNTIME_COMMAND_TIMEOUT_SECONDS` | Default per-command `shell_exec` timeout |
| `agent_runtime.hitl_timeout_seconds` | `AGENT_RUNTIME_HITL_TIMEOUT_SECONDS` | Expiration window for pending HITL tool approvals |

### 3.3 Smoke-Check Capabilities and JWKS

After restarting FireCortex:

```bash
# 1. Confirm agentWorkspace capability is active
curl -fsS https://chat.example.org/api/v1/capabilities | jq .

# 2. Confirm Ed25519 public key is published via RFC 7517 JWKS
curl -fsS https://chat.example.org/api/v1/mcp/jwks.json | jq .
# Alias also available at:
curl -fsS https://chat.example.org/api/v1/.well-known/mcp-jwks.json | jq .
```

---

## 4. Generic `<org>-ai-integration` External Integration Guide

FireCortex keeps all organization-specific authentication adapters, internal business APIs, and branding completely **outside** the core repository (`docs/AGENT_RUNTIME.md` ADR-03). Organizations maintain a small private repository (e.g., `<org>-ai-integration`) with three decoupled components:

1. **Branding & Config Overlay (`config.json`)**: White-label logo/title/PWA icons via `branding.*` ([docs/BRANDING.md](./BRANDING.md)), model routing, and group quotas configured through the admin console.
2. **External OIDC Bridge (`sso-oidc-bridge`, optional)**:
   - If your organization's identity provider already supports standard OIDC, configure it directly in FireCortex **Admin Console → Identity Providers**.
   - If your organization uses legacy CAS, SAML 2.0, or a proprietary SSO, deploy a thin external OIDC bridge (e.g., Dex, Casdoor, or a small stateless service) that translates the legacy login into standard OIDC Authorization Code + PKCE and emits a stable organization identifier in the OIDC `sub` claim.
   - Register the FireCortex callback URL `<PUBLIC_API_BASE_URL>/api/v1/auth/providers/<provider-slug>/callback`.
3. **Internal Business MCP Server(s) (`org-mcp-server`)**:
   - Implement MCP Streamable HTTP JSON-RPC (`initialize`, `notifications/initialized`, `tools/list`, `tools/call`).
   - In FireCortex Admin Console, register the server with:
     - `user_assertion_mode = "signed_jwt"`
     - `user_assertion_audience = "https://mcp.internal.example"` (or omit to default to the server URL origin)
     - `user_assertion_provider_slugs = ["org-oidc"]` (strict least-privilege allowlist; never expose unrelated identity providers)
     - `request_timeout_ms` tuned for internal backend latency (e.g., `30000`)
   - Mark any state-changing or sensitive write tools (`submit_form`, `send_notice`, `delete_record`) with **`requires_approval = true`** so FireCortex pauses the Agent Run and enforces Human-in-the-Loop (HITL) approval before calling the MCP server.

### 4.1 Verifying `X-FireCortex-User-Assertion` in an External MCP Server

Every `tools/call` request from FireCortex carries a short-lived EdDSA JWT in the `X-FireCortex-User-Assertion` header (never sent during `initialize` or `tools/list`, and strictly stripped when `user_assertion_mode = "none"`).

Your MCP server **MUST** enforce all of the following fail-closed checks before executing any user-scoped action:

1. **Fetch & Cache JWKS**: Poll `GET <FIRECORTEX_API>/api/v1/mcp/jwks.json` (respect `Cache-Control: public, max-age=300`; refresh on an unrecognized `kid`).
2. **Pin Signing Algorithm**: Accept **only** `alg == "EdDSA"` (OKP `Ed25519`). Reject `alg=none`, `HS256`, `RS256`, or any algorithm mismatch.
3. **Validate Signature & Standard Claims**:
   - Signature matches the Ed25519 JWK for `header.kid`
   - `iss == "firecortex"`
   - `aud` exactly equals your MCP server's configured audience / origin (prevents cross-server token replay)
   - `iat <= now < exp` (reject expired or future-dated tokens)
   - `jti` is non-empty (optionally record `jti` in a 120s replay cache if your tool is non-idempotent)
4. **Extract Authorized Identity**: Read `user_id`, `role`, and look up the expected provider slug in `identities[]` (`{ "provider": "org-oidc", "subject": "<external-id>" }`). Never trust unverified `_meta` fields alone for authorization.

Minimal verification example (Go, using standard Ed25519 JWKS verification):

```go
// Pseudocode / reference handler inside your external <org>-ai-integration MCP server:
rawToken := r.Header.Get("X-FireCortex-User-Assertion")
if rawToken == "" {
    http.Error(w, "missing user assertion", http.StatusUnauthorized)
    return
}

// 1. Verify EdDSA JWT against cached JWKS from GET <FIRECORTEX_API>/api/v1/mcp/jwks.json
//    Pin valid algorithm strictly to ["EdDSA"], require exp/iat/jti,
//    validate iss == "firecortex" and aud == "https://mcp.internal.example".
claims, err := verifyEdDSAAssertion(rawToken, jwksCache, "firecortex", "https://mcp.internal.example")
if err != nil {
    http.Error(w, "invalid user assertion", http.StatusUnauthorized)
    return
}

// 2. Map the verified external identity for least-privilege downstream authorization
var orgSubject string
for _, id := range claims.Identities {
    if id.Provider == "org-oidc" {
        orgSubject = id.Subject
        break
    }
}
if orgSubject == "" {
    http.Error(w, "required external identity missing", http.StatusForbidden)
    return
}
// Execute downstream query strictly scoped to orgSubject + log claims.RequestID / claims.JTI.
```

---

## 5. Monitoring, Audit Logging & Alert Thresholds

### 5.1 Telemetry Sources

- **Pool & Watermark Metrics**:
  - Directly from `sandboxd`: `GET /v1/stats`
  - Via FireCortex Admin API: `GET /api/v1/admin/agent-runtime/stats` (includes `healthy`, `activeRuns`, and embedded `sandboxStats`)
- **Structured Audit Logs**:
  - `sandboxd` writes newline-delimited JSON events to `/var/log/sandboxd/audit.jsonl`, each correlated with `user_id`, `conversation_id`, `request_id`, `session_id`, and `sandbox_id`:
    - Lifecycle: `sandbox_lease_claim`, `sandbox_lease_reuse`, `sandbox_lease_idle`, `sandbox_lease_reclaim`, `sandbox_lru_eviction`, `sandbox_lease_release`
    - Execution: `sandbox_exec_start`, `sandbox_exec_complete`, `sandbox_exec_timeout`, `sandbox_exec_oom`
    - Queue pressure: `sandbox_queue_rejected`, `sandbox_queue_timeout`
    - Security & quota: `quota_rejected`, `symlink_rejected`, `auth_rejected`, `workspace_mutated`
  - Configure `logrotate` on `/var/log/sandboxd/audit.jsonl` (daily rotation, 30–90 day retention, `copytruncate`) and ship to your SIEM / Loki / Elasticsearch stack.

### 5.2 Recommended Alert Thresholds

| Metric / Signal | Source | Warning Threshold | Critical Threshold | Action |
| --- | --- | --- | --- | --- |
| Warm-pool slot hit rate `warmHits / (warmHits + coldStarts)` | `/v1/stats` | `< 70%` over 5m | `< 40%` over 5m | Increase `--warm-pool` (e.g., 8 → 16) or check containerd image pull/start latency |
| Wait queue depth `queueDepth / maxQueueDepth` | `/v1/stats` | `> 50%` for 2m | `> 85%` for 1m | Raise `--max-sandboxes` if RAM/CPU permits, or inspect runaway long commands |
| Wait queue P95 latency | Client / OTel | `> 1,500 ms` | `> 5,000 ms` | Check active sandbox saturation & LRU churn (`lruEvictions` rate) |
| Queue rejections / timeouts (`sandbox_queue_rejected`, `sandbox_queue_timeout`) | Audit JSONL | `> 5 / 5m` | `> 25 / 5m` | Scale sandbox pool capacity or add a second `sandboxd` node |
| Symlink escape attempts (`symlinkRejections` / `symlink_rejected`) | `/v1/stats` + Audit | `>= 1` | `>= 10 / 15m` | Immediate security review of `user_id` & `command` history; suspend abusive account if malicious |
| Unauthorized `sandboxd` probes (`auth_rejected`) | Audit JSONL | `>= 1` | `>= 5 / 5m` | Verify Unix socket `0660` permissions, mTLS certs, and token sync |
| Quota rejections (`quotaRejections` / `quota_rejected`) | `/v1/stats` + Audit | `> 20 / 15m` | `> 100 / 15m` | Check for disk/inode bomb abuse by a single `user_id` or raise normal user quotas |
| OOM kills (`oomKills` / `sandbox_exec_oom`) | `/v1/stats` + Audit | `> 10 / 15m` | `> 50 / 15m` | Inspect if legitimate workloads need `--sandbox-memory-mb 1536` vs memory bomb abuse |
| Command timeouts (`timeouts` / `sandbox_exec_timeout`) | `/v1/stats` + Audit | `> 15 / 15m` | `> 60 / 15m` | Check for fork-bomb / infinite-loop abuse or CPU starvation |
| Workspace disk utilization `diskUsedBytes / diskTotalBytes` | `/v1/stats` | `> 75%` | `> 88%` | Expand XFS volume or enforce workspace retention/cleanup policy |
| Host memory utilization `memoryUsedBytes / memoryTotalBytes` | `/v1/stats` | `> 80%` | `> 90%` | Reduce `--max-sandboxes` or `--sandbox-memory-mb` immediately to preserve OS reserve |

---

## 6. Pre-Go-Live Security & Load Verification

Run both verification tools from the `sandboxd/` module before enabling `agent_runtime.enabled = true` in production (and after every major host kernel, `runsc`, or `sandboxd` upgrade).

### 6.1 Automated Adversarial Red-Team Suite (`sandboxd-redteam`)

```bash
cd sandboxd

# 1. Self-contained embedded check (verifies OCI/nsjail policies, symlinks, FIFO DoS, traversal,
#    fork-bomb timeout + 0 orphans, disk/inode 507 bombs + recovery, secret scrubbing, tenant isolation)
CGO_ENABLED=0 go run ./cmd/sandboxd-redteam

# 2. JSON output for CI / compliance artifact archival
CGO_ENABLED=0 go run ./cmd/sandboxd-redteam --format json > redteam-report.json

# 3. Live staging/production endpoint check (against real gVisor sandboxd over Unix socket or mTLS)
CGO_ENABLED=0 go run ./cmd/sandboxd-redteam \
  --endpoint unix:///run/sandboxd/sandboxd.sock \
  --auth-token "$SANDBOXD_AUTH_TOKEN"
```

**Go-live gate:** `failed == 0` (exit code `0`). Note: against a live server with 2 GiB / 20,000 inode production limits, `disk_and_inode_bomb_defense` safely skips filling 2 GiB; run it against a staging instance with low quotas or embedded mode to validate HTTP `507` enforcement.

### 6.2 300-Concurrent Conversation Load Benchmark (`sandboxd-bench`)

```bash
cd sandboxd

# 1. Fast round-based regression check (300 concurrent conversations, 20% shell / 80% workspace FS)
CGO_ENABLED=0 go run ./cmd/sandboxd-bench \
  -conversations 300 \
  -shell-ratio 0.20 \
  -rounds 2 \
  -max-sandboxes 40 \
  -warm-pool 8

# 2. Sustained 10s capacity benchmark against live staging gVisor sandboxd
CGO_ENABLED=0 go run ./cmd/sandboxd-bench \
  -endpoint unix:///run/sandboxd/sandboxd.sock \
  -auth-token "$SANDBOXD_AUTH_TOKEN" \
  -conversations 300 \
  -shell-ratio 0.20 \
  -duration 10s \
  -format text
```

**Go-live gates on target 32C / 128 GB hardware:**
- `Failed == 0`, `QueueFull == 0`, `QueueTimeout == 0`, `OOMKills == 0`
- `WarmPoolHitRate >= 70%` under steady-state churn
- `Wait Queue P95 < 1500 ms` and `Workspace FS P95 < 250 ms`
- Host memory stays below 80% with zero swap activity (`free -h` shows swap used `0`)

### 6.3 Full-Stack FireCortex ↔ `sandboxd` E2E Test

```bash
cd backend
CGO_ENABLED=0 go test -v -count=1 -run TestPhase3 ./internal/application/agent
```

---

## 7. Disaster Recovery, Incident Response & Rollback Checklist

### 7.1 Emergency Kill-Switch (Zero Impact to Normal Chat)

If `sandboxd` or host sandboxing experiences an incident, disable only the Agent Runtime without disrupting regular chat, RAG, or non-sandbox MCP tools:

1. Set `agent_runtime.enabled` to `false` in FireCortex `config.json` (or `AGENT_RUNTIME_ENABLED=false` in systemd override).
2. Restart FireCortex: `sudo systemctl restart firecortex`.
3. Confirm `GET /api/v1/capabilities` returns `"agentWorkspace": false` — the web UI automatically hides workspace and shell controls.

### 7.2 Safe `sandboxd` Restart / Upgrade

Persistent user workspaces under `/var/lib/sandboxd/workspaces/<userID>` are decoupled from ephemeral sandboxes:

1. `sudo systemctl stop sandboxd` gracefully drains HTTP requests and destroys active/idle sandbox containers while leaving all workspace files intact.
2. Replace `/opt/sandboxd/sandboxd` (verify SHA-256 checksum) and start: `sudo systemctl start sandboxd`.
3. Verify `/healthz`, `/v1/stats` (`warmPoolCount` refills to target), and check `journalctl -u sandboxd -n 50`.

### 7.3 Workspace Backup & Restore

- Take periodic LVM/XFS snapshots of `/var/lib/sandboxd/workspaces` (never follow symlinks when backing up: use `rsync -aX --safe-links` or block-level snapshots).
- When restoring to a fresh XFS `prjquota` volume, `sandboxd` automatically re-applies deterministic project IDs (`ProjectIDForUser`) and hard byte/inode limits on the next workspace access.

### 7.4 MCP Ed25519 Signing Key Rotation

1. Generate a new Ed25519 seed/keypair and stage it securely.
2. Update `security.mcp_user_assertion_ed25519_private_key` in FireCortex `config.json` and restart FireCortex.
3. Because JWT tokens carry a short 60s TTL and include `kid` (RFC 7638 thumbprint), downstream MCP servers that refresh `/api/v1/mcp/jwks.json` on unknown `kid` seamlessly transition to the new key within seconds.

### 7.5 Suspected Tenant Abuse Containment

1. Query `/var/log/sandboxd/audit.jsonl` by `user_id` (`jq 'select(.user_id=="<id>")' /var/log/sandboxd/audit.jsonl`).
2. Suspend the user account in FireCortex Admin Console and revoke active sessions.
3. Release any active sandbox immediately via FireCortex Admin API or `POST /v1/sandboxes/release` on `sandboxd`.
4. Preserve the user's `/var/lib/sandboxd/workspaces/<userID>` snapshot and correlated audit logs (`conversation_id`, `request_id`) for forensic review before cleanup.
