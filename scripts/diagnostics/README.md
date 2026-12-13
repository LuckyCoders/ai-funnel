# Funnel diagnostics

Repeatable checks for discovery, inference and custom upstreams over SSH. Requires PowerShell 7 and OpenSSH locally, plus Docker, Python 3.7+ and curl on the server. curl must also be available in the Funnel container. No packages are installed automatically.

## Credentials and connection

Create a private `.env.diagnostic` in the repository root; `.env.*` is already excluded from Git. Reuse an existing client key:

```dotenv
AI_FUNNEL_SSH_HOST=my-server
AI_FUNNEL_KEY=<existing-client-key>
AI_FUNNEL_BASE_URL=https://funnel.example.com/providers/custom/custom-example/v1
AI_FUNNEL_MODEL=<model-id>
```

A file containing only `KEY=...` is also supported; pass `-SshHost`, `-BaseUrl` and `-Model` explicitly. Single and double quotes around values are accepted. The env file is parsed as data, never executed. Preserve the file with permissions appropriate for a credential.

The source and configuration travel through SSH stdin. Bearer credentials reach curl through stdin, rather than process arguments. Redirects are not followed. Output contains selected metadata, status codes, timings and usage totals; prompts, response text, arbitrary upstream error messages and credentials are omitted. Explicit upstream modes use the connector's stored credential on the server, subject to the client's account/model grants, without copying it to the local machine.

## Discovery and generation

Run from the repository root, replacing the SSH alias and container name with your deployment's values:

```powershell
./scripts/diagnostics/Invoke-FunnelDiagnostics.ps1 -SshHost my-server -Container ai-funnel
```

The default run checks discovery through the server's `127.0.0.1:4310` and the configured public URL, and reports container metadata and recent request statuses.

Add two small generation probes: non-streaming through the local Funnel and SSE through its public URL:

```powershell
./scripts/diagnostics/Invoke-FunnelDiagnostics.ps1 -SshHost my-server -Container ai-funnel -Generate
```

The synthetic prompt is `Reply exactly OK.` with an output cap of 16 by default. `-MaxOutputTokens` accepts 1–256 and `-TimeoutSeconds` accepts 1–300. Provider reasoning and usage reporting can affect actual consumption. Custom Responses and Chat Completions connections are supported; Chat Completions uses its own endpoint and output-limit field. Native Codex/Claude routes currently support discovery only. A connection that disables a tested request mode will report its real policy error.

Useful options:

| Option             | Behavior                                                                                         |
| ------------------ | ------------------------------------------------------------------------------------------------ |
| `-EnvFile path`    | Read another private credential file without copying it.                                         |
| `-LocalOnly`       | Omit public probes. Discovery plus generation consumes two client requests.                      |
| `-InsideContainer` | Run local curl probes on loopback inside the Funnel container, bypassing Docker port publishing. |
| `-IdentifyKey`     | Match the client's digest to stored permissions, and print only selected key metadata.           |
| `-DirectUpstream`  | Add one equivalent probe directly from the container to the configured custom upstream.          |

`-IdentifyKey` and `-DirectUpstream` require server-side `cryptography` and permission to read the encrypted data volume. The expected data mount is `/app/data`. No key is created, rotated, archived or deleted, and the working service is not restarted.

**Request allowance:** default discovery consumes two authenticated requests from the client's daily cap. `-Generate` adds two generations, making four client requests total. `-DirectUpstream` adds one upstream request (discovery by default, generation with `-Generate`) without using the Funnel request allowance. Discovery also consumes the Funnel daily request cap.

## Go HTTP tracing

```powershell
./scripts/diagnostics/Invoke-FunnelDiagnostics.ps1 -SshHost my-server -Container ai-funnel -TraceHttp
```

Requires local Go, a Linux/amd64 server and server-side `cryptography`. Builds `httptrace.go` under the ignored `.scratch/diagnostics` directory, transfers it through SSH stdin and runs a temporary helper inside the container. The remote helper is removed in `finally`; the upstream credential stays on the server.

Two independent Go clients compare the default transport (HTTP/2 when negotiated) against HTTP/1.1. Each reuses its transport for discovery followed by two small Responses generations. `reused` reports connection reuse and `alpn` reports TLS protocol selection. This mode replaces normal probes and performs **two discovery requests plus four paid generation probes directly upstream**. It supports custom Responses only and does not consume the Funnel client's request cap.

## Isolated runtime comparison

```powershell
./scripts/diagnostics/Invoke-FunnelDiagnostics.ps1 -SshHost my-server -Container ai-funnel -CompareRuntime
```

Requires Docker/root permissions and server-side `cryptography`. Creates two temporary containers from the working service's **immutable image ID**, using its UID/GID: one default runtime and one with `GODEBUG=http2client=0`. Each receives a separate encrypted state with only the selected custom connector and the checked client's digest/grants. OAuth credentials, sessions and other providers or keys are excluded. The working data volume is never mounted in these instances.

Ports are published only on `127.0.0.1`. Use `-Networks network-one,network-two` to repeat with explicit Docker networks. Each temporary instance performs one small Responses generation. Temporary containers and data are removed in `finally`. These requests do not update the production instance's client counters. This mode replaces normal probes.

## Results

Output is newline-delimited JSON. Exit code `0` means all probes passed, `1` means a probe failed, and `2` means preparation failed. A Responses SSE stream must contain a completed terminal event; HTTP 200 alone is insufficient. Interrupted streams and HTML challenge pages must not be reported as successful generations.

- Discovery succeeds, inference hangs: catalog access works, but inference health remains unconfirmed.
- Direct upstream succeeds while different client keys hang through Funnel: investigate shared runtime/transport behavior before replacing credentials.
- Local succeeds and public fails: inspect the ingress, tunnel and edge policy. An edge-generated 403 differs from Funnel's `permission_error`.
- An old connector URL returns `permission_error`: check the current base URL and grants.
- HTTP 429: check the client's daily cap and upstream rate limits.

Restarting a service interrupts active requests. Perform operational changes separately with the deployment owner's authorization, then repeat the same checks with the same credential file. Successful short probes cannot guarantee that long conversations or later requests will succeed.

## Local verification

Tests use fixtures and mocked subprocesses, without SSH, credentials or paid requests:

```powershell
python -B -m unittest discover -s scripts/diagnostics -p 'test_*.py'
go test ./scripts/diagnostics
```
