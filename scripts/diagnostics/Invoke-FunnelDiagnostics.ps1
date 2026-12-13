[CmdletBinding()]
param(
    [string]$EnvFile = '.env.diagnostic',
    [string]$SshHost,
    [string]$Container = 'ai-funnel',
    [string]$BaseUrl,
    [string]$Model,
    [string[]]$Networks = @(),
    [ValidateRange(1, 300)][int]$TimeoutSeconds = 40,
    [ValidateRange(1, 256)][int]$MaxOutputTokens = 16,
    [switch]$Generate,
    [switch]$DirectUpstream,
    [switch]$IdentifyKey,
    [switch]$TraceHttp,
    [switch]$CompareRuntime,
    [switch]$InsideContainer,
    [switch]$LocalOnly
)

$ErrorActionPreference = 'Stop'
if ($TraceHttp -and $CompareRuntime) { throw 'Choose either -TraceHttp or -CompareRuntime.' }
$values = @{}
foreach ($line in Get-Content -LiteralPath $EnvFile) {
    if ($line -match '^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*?)\s*$') {
        $values[$Matches[1]] = $Matches[2].Trim().Trim('"', "'")
    }
}
$clientKey = $values['AI_FUNNEL_KEY']
if (-not $clientKey) { $clientKey = $values['KEY'] }
if (-not $clientKey -or $clientKey -match '\s') { throw 'Supply AI_FUNNEL_KEY or KEY in the local env file, without whitespace.' }
if (-not $SshHost) { $SshHost = $values['AI_FUNNEL_SSH_HOST'] }
if (-not $SshHost) { throw 'Supply -SshHost or AI_FUNNEL_SSH_HOST.' }
if ($SshHost.StartsWith('-') -or $SshHost -match '\s') { throw 'Use a single SSH host or alias, without options.' }
if (-not $BaseUrl) { $BaseUrl = $values['AI_FUNNEL_BASE_URL'] }
if (-not $Model) { $Model = $values['AI_FUNNEL_MODEL'] }
if (-not $Model) { $Model = 'gpt-6.2-sol' }
if (-not $BaseUrl) { throw 'Supply -BaseUrl or AI_FUNNEL_BASE_URL.' }

$config = @{
    key = $clientKey
    base_url = $BaseUrl.TrimEnd('/')
    container = $Container
    model = $Model
    timeout = $TimeoutSeconds
    max_output_tokens = $MaxOutputTokens
    generate = [bool]$Generate
    direct_upstream = [bool]$DirectUpstream
    identify_key = [bool]$IdentifyKey
    compare_runtime = [bool]$CompareRuntime
    networks = @($Networks)
    inside_container = [bool]$InsideContainer
    local_only = [bool]$LocalOnly
}
if ($TraceHttp) {
    $traceDir = Join-Path $PSScriptRoot '../../.scratch/diagnostics'
    New-Item -ItemType Directory -Path $traceDir -Force | Out-Null
    $binary = Join-Path $traceDir 'httptrace-linux-amd64'
    $oldOS, $oldArch = $env:GOOS, $env:GOARCH
    try {
        $env:GOOS, $env:GOARCH = 'linux', 'amd64'
        go build -o $binary (Join-Path $PSScriptRoot 'httptrace.go')
        if ($LASTEXITCODE -ne 0) { throw 'Go trace build failed.' }
    } finally {
        $env:GOOS, $env:GOARCH = $oldOS, $oldArch
    }
    $config.trace_binary = [Convert]::ToBase64String([System.IO.File]::ReadAllBytes($binary))
}
$payload = @{
    config = $config
    script = Get-Content -LiteralPath (Join-Path $PSScriptRoot 'funnel_diagnostics.py') -Raw
} | ConvertTo-Json -Depth 10 -Compress

# The source and credentials travel over SSH stdin, never command arguments.
# The default probes create no remote files or credentials and do not restart services.
$bootstrap = 'python3 -c ''import json,sys; p=json.load(sys.stdin); CONFIG=p["config"]; exec(compile(p["script"],"funnel_diagnostics.py","exec"))'''
$payload | ssh -o BatchMode=yes -o ConnectTimeout=10 $SshHost $bootstrap
if ($LASTEXITCODE -ne 0) { throw "Diagnostics failed (exit $LASTEXITCODE). See sanitized results above." }
