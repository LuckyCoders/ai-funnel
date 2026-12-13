"""Production state is read-only. Invoked over SSH by Invoke-FunnelDiagnostics.ps1.

Default: local/public discovery. --Generate adds two tiny Responses calls.
Secrets are used only for the configured service's normal Bearer authentication.
"""

import base64
import concurrent.futures
import hashlib
import json
import os
import pathlib
import re
import subprocess
import sys
import tempfile
import time
import uuid
import urllib.parse
import urllib.request


def validate_url(value):
    url = urllib.parse.urlsplit(value)
    if (
        url.scheme not in ("http", "https")
        or not url.hostname
        or url.username is not None
        or url.password is not None
        or url.query
        or url.fragment
        or any(ord(c) < 33 for c in value)
    ):
        raise ValueError("Use an HTTP(S) base URL without credentials or query parameters")
    return url


def scrub(value, secrets):
    if isinstance(value, str):
        for secret in secrets:
            if secret:
                value = value.replace(secret, "[redacted]")
        return value
    if isinstance(value, dict):
        return {k: scrub(v, secrets) for k, v in value.items()}
    if isinstance(value, list):
        return [scrub(v, secrets) for v in value]
    return value


def sse_events(raw):
    """Yield only blank-line-terminated events; drop a truncated final event."""
    data = []
    for line in raw.splitlines(keepends=True):
        if not line.endswith(("\n", "\r")):
            break
        line = line.rstrip("\r\n")
        if line == "":
            if data:
                yield "\n".join(data)
            data = []
        elif line.startswith("data:"):
            value = line[5:]
            data.append(value[1:] if value.startswith(" ") else value)


def response_summary(raw, stream):
    result = {}
    try:
        body = json.loads(raw)
        if not isinstance(body, dict):
            return result
        if isinstance(body.get("data"), list):
            result["models"] = [m["id"] for m in body["data"] if isinstance(m, dict) and isinstance(m.get("id"), str)]
        if isinstance(body.get("status"), str):
            result["response_status"] = body["status"]
        if isinstance(body.get("choices"), list):
            result["completed"] = any(isinstance(c, dict) and c.get("finish_reason") for c in body["choices"])
        if isinstance(body.get("usage"), dict):
            result["usage"] = {k: v for k, v in body["usage"].items() if isinstance(v, (int, float))}
        if isinstance(body.get("error"), dict):
            result["error"] = {k: body["error"][k] for k in ("code", "type") if isinstance(body["error"].get(k), str)}
    except (ValueError, TypeError):
        if stream:
            types = []
            chat_done = False
            for data in sse_events(raw):
                if data.strip() == "[DONE]":
                    chat_done = True
                    continue
                try:
                    event = json.loads(data)
                except ValueError:
                    continue
                if isinstance(event, dict) and isinstance(event.get("type"), str):
                    types.append(event["type"])
                if isinstance(event, dict):
                    chat_done |= any(isinstance(c, dict) and bool(c.get("finish_reason")) for c in event.get("choices", []))
                    if event.get("error") is not None:
                        types.append("error")
            result["completed"] = "response.completed" in types or chat_done
            result["failed"] = "response.failed" in types or "error" in types
            result["incomplete"] = "response.incomplete" in types
            result["event_count"] = len(types)
    return result


def successful(result):
    if result["curl_exit"] != 0 or not 200 <= result["http"] < 300 or "error" in result or result.get("failed") or result.get("incomplete"):
        return False
    if "models" in result:
        return True
    return result.get("completed", False) or result.get("response_status") == "completed"


def probe(config, label, url, key, stream=None, container=False, wire_api="responses"):
    validate_url(url)
    if not key or any(ord(c) < 33 for c in key):
        raise ValueError("Invalid credential format")
    curl_config = "url = " + json.dumps(url) + "\nheader = " + json.dumps("Authorization: Bearer " + key) + "\n"
    if stream is not None:
        body = {"model": config["model"], "stream": stream}
        if wire_api == "chat_completions":
            body.update(messages=[{"role": "user", "content": "Reply exactly OK."}], max_tokens=config["max_output_tokens"])
        else:
            body.update(input="Reply exactly OK.", max_output_tokens=config["max_output_tokens"])
        curl_config += 'header = "Content-Type: application/json"\ndata = ' + json.dumps(json.dumps(body)) + "\n"
    command = (["docker", "exec", "-i", config["container"]] if container else []) + [
        "curl", "--disable", "--config", "-", "--silent", "--show-error", "--no-buffer",
        "--connect-timeout", "5", "--max-time", str(config["timeout"]),
        "--max-filesize", "1048576", "--proto", "=http,https",
        "--write-out", "\nFUNNEL_DIAGNOSTICS:%{http_code} %{time_starttransfer} %{time_total}",
    ]
    # Redirects are deliberately not followed. Secret headers are stdin only.
    p = subprocess.run(command, input=curl_config, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=config["timeout"] + 10)
    raw, marker, timing = p.stdout.rpartition("\nFUNNEL_DIAGNOSTICS:")
    parts = timing.split() if marker else []
    result = {"test": label, "curl_exit": p.returncode, "http": int(parts[0]) if len(parts) == 3 else 0, "bytes": len(raw.encode())}
    if len(parts) == 3:
        result.update(first_byte_seconds=float(parts[1]), total_seconds=float(parts[2]))
    result.update(response_summary(raw, stream))
    if p.stderr:
        result["transport_error"] = p.stderr[:500]
    return result


def inspect_container(config):
    info = json.loads(subprocess.check_output(["docker", "inspect", config["container"]]))[0]
    root = next((m["Source"] for m in info["Mounts"] if m["Destination"] == "/app/data"), None)
    if root is None:
        raise ValueError("Expected /app/data mount not found")
    env = dict(e.split("=", 1) for e in info["Config"]["Env"] if "=" in e)
    public = {"test": "container", "running": info["State"]["Running"], "started_at": info["State"]["StartedAt"], "image": info["Config"]["Image"], "image_id": info["Image"], "user": info["Config"].get("User"), "networks": list(info["NetworkSettings"]["Networks"])}
    return pathlib.Path(root), env, public


def read_encrypted_state(root):
    # Optional dependency, only for explicit IdentifyKey / DirectUpstream modes.
    from cryptography.hazmat.primitives.ciphers.aead import AESGCM

    data = (root / "state.enc").read_bytes()
    return json.loads(AESGCM((root / "master.key").read_bytes()).decrypt(data[:12], data[12:], None))


def assigned_account(config, encrypted, connection_id):
    digest = hashlib.sha256(config["key"].encode()).hexdigest()
    key = next(k for k in encrypted["keys"].values() if k.get("hash") == digest)
    grant = next(g for g in key["grants"] if g["connectionId"] == connection_id)
    if (config.get("generate") or config.get("trace_binary")) and grant.get("models") is not None and config["model"] not in grant["models"]:
        raise ValueError("Model is not assigned to this client key")
    allowed = grant.get("accountIds")
    accounts = [a for a in encrypted["connections"][connection_id]["customAccounts"] if a["enabled"] and (allowed is None or a["id"] in allowed)]
    if not accounts:
        raise ValueError("No active assigned upstream account")
    return min(accounts, key=lambda a: a.get("lastUsedAt") or "")


def run_trace(config, upstream, emit, account):
    if upstream.get("provider") != "custom" or upstream.get("wireApi") != "responses":
        raise ValueError("Go trace requires a custom Responses upstream")
    validate_url(upstream["baseUrl"])
    # Random temporary names, only our own exact file is removed in the container.
    with tempfile.TemporaryDirectory(prefix="funnel-httptrace-") as folder:
        binary = pathlib.Path(folder) / "httptrace"
        binary.write_bytes(base64.b64decode(config["trace_binary"], validate=True))
        binary.chmod(0o755)
        target = "/tmp/" + pathlib.Path(folder).name
        try:
            subprocess.run(["docker", "cp", str(binary), config["container"] + ":" + target], check=True, capture_output=True)
            payload = json.dumps({"url": upstream["baseUrl"], "key": account["apiKey"], "model": config["model"]})
            result = subprocess.run(["docker", "exec", "-i", config["container"], target], input=payload, text=True, capture_output=True, timeout=65)
            failed = result.returncode != 0
            for line in result.stdout.splitlines():
                record = json.loads(line)
                emit(scrub(record, [account["apiKey"]]))
                value = record.get("value", {})
                if isinstance(value, dict):
                    failed |= "transport_error" in value or value.get("read_error", False) or ("http" in value and value["http"] != 200)
            return 1 if failed else 0
        finally:
            subprocess.run(["docker", "exec", "--user", "0:0", config["container"], "rm", "-f", target], check=True, capture_output=True, timeout=10)


def isolated_state(config, encrypted, connection_id):
    key_hash = hashlib.sha256(config["key"].encode()).hexdigest()
    original = next(k for k in encrypted["keys"].values() if k.get("hash") == key_hash)
    conn = encrypted["connections"][connection_id]
    if conn.get("provider") != "custom" or conn.get("wireApi") != "responses":
        raise ValueError("Runtime comparison requires a custom Responses connection")
    fields = ("id", "name", "hash", "prefix", "enabled", "archivedAt", "expiresAt", "dailyLimit", "maxRequestBodyMiB", "createdAt", "grants")
    key = {field: original[field] for field in fields if field in original}
    key["grants"] = [g for g in key["grants"] if g["connectionId"] == connection_id]
    # Only this connector and this client's existing hash. No original sessions,
    # account tokens, refresh tokens, admin token, other keys or other providers.
    return {"connections": {connection_id: conn}, "keys": {key["id"]: key}, "auths": {}, "sessions": {}, "usage": {}, "requests": [], "snapshots": {}}


def compare_runtime(config, encrypted, connection_id, image, emit):
    """Isolate the installed binary from production state. No OAuth credentials."""
    from cryptography.hazmat.primitives.ciphers.aead import AESGCM

    state = isolated_state(config, encrypted, connection_id)
    results = []
    uid = int(subprocess.check_output(["docker", "exec", config["container"], "id", "-u"]))
    gid = int(subprocess.check_output(["docker", "exec", config["container"], "id", "-g"]))
    for mode in ("default", "http1"):
        name = "funnel-diagnostic-" + uuid.uuid4().hex
        with tempfile.TemporaryDirectory(prefix=name + "-") as directory:
            root = pathlib.Path(directory)
            master, nonce = os.urandom(32), os.urandom(12)
            (root / "master.key").write_bytes(master)
            (root / "state.enc").write_bytes(nonce + AESGCM(master).encrypt(nonce, json.dumps(state).encode(), None))
            for f in root.iterdir():
                f.chmod(0o600)
                os.chown(str(f), uid, gid)
            os.chown(str(root), uid, gid)
            command = ["docker", "run", "--detach", "--name", name, "--user", str(uid) + ":" + str(gid), "--publish", "127.0.0.1::4310", "--volume", directory + ":/app/data", "--env", "HOST=0.0.0.0", "--env", "PORT=4310", "--env", "DATA_DIR=/app/data"]
            networks = config.get("networks", [])
            if networks:
                command += ["--network", networks[0]]
            if mode == "http1":
                command += ["--env", "GODEBUG=http2client=0"]
            try:
                subprocess.run(command + [image], check=True, capture_output=True, timeout=20)
                for network in networks[1:]:
                    subprocess.run(["docker", "network", "connect", network, name], check=True, capture_output=True, timeout=10)
                info = json.loads(subprocess.check_output(["docker", "inspect", name]))[0]
                port = info["NetworkSettings"]["Ports"]["4310/tcp"][0]["HostPort"]
                origin = "http://127.0.0.1:" + port
                for _ in range(20):
                    try:
                        with urllib.request.urlopen(origin + "/api/session", timeout=1):
                            break
                    except Exception:
                        time.sleep(0.5)
                result = probe(config, "isolated runtime " + mode, origin + "/providers/custom/" + connection_id + "/v1/responses", config["key"], False)
                emit(result)
                results.append(result)
            finally:
                # Remove only the uniquely named container created by this call.
                subprocess.run(["docker", "rm", "--force", name], check=True, capture_output=True, timeout=20)
    return 0 if all(successful(r) for r in results) else 1


def main(config):
    public = validate_url(config["base_url"])
    match = re.fullmatch(r"/providers/(custom|codex|claude)/([^/]+)(/v1|/backend-api/codex)?", public.path)
    if not match:
        raise ValueError("Expected a current /providers/<provider>/<connection-id> base URL")
    if match[1] == "custom" and match[3] != "/v1":
        raise ValueError("Custom base URLs must end with /v1")
    if not 1 <= config["timeout"] <= 300 or not 1 <= config["max_output_tokens"] <= 256:
        raise ValueError("Invalid timeout or output cap")
    secrets = [config["key"]]

    def emit(value):
        print(json.dumps(scrub(value, secrets), ensure_ascii=True), flush=True)

    root, env, container = inspect_container(config)
    emit(container)
    connection_id = match[2]
    admin = env.get("ADMIN_TOKEN") or (root / "admin-token").read_text().strip()
    secrets.append(admin)
    # Read local dashboard state, but never print whole responses or request bodies.
    request = urllib.request.Request("http://127.0.0.1:4310/api/state", headers={"Authorization": "Bearer " + admin})
    with urllib.request.urlopen(request, timeout=15) as response:
        state = json.load(response)
    conn = next((c for c in state["connections"] if c["id"] == connection_id), None)
    if conn is None:
        raise ValueError("Connection not found")
    emit({"test": "connection", **{k: conn.get(k) for k in ("id", "name", "enabled", "wireApi", "supportsStreaming", "supportsNonStreaming")}})
    for record in [r for r in state.get("requests", []) if r.get("connectionId") == connection_id][:5]:
        emit({"test": "recent_request", **{k: record.get(k) for k in ("id", "at", "model", "status", "errorCode", "durationMs", "transport")}})

    encrypted = read_encrypted_state(root) if config.get("identify_key") or config.get("direct_upstream") or config.get("trace_binary") or config.get("compare_runtime") else None
    if config.get("identify_key"):
        digest = hashlib.sha256(config["key"].encode()).hexdigest()
        key = next((k for k in encrypted["keys"].values() if k.get("hash") == digest), None)
        emit({"test": "identify_key", "found": key is not None, **({k: key.get(k) for k in ("id", "name", "enabled", "archivedAt", "expiresAt", "dailyLimit", "grants")} if key else {})})

    if config.get("trace_binary"):
        return run_trace(config, encrypted["connections"][connection_id], emit, assigned_account(config, encrypted, connection_id))
    if config.get("compare_runtime"):
        return compare_runtime(config, encrypted, connection_id, container["image_id"], emit)

    local = "http://127.0.0.1:4310" + public.path
    bases = [("local", local)] if config.get("local_only") else [("local", local), ("public", config["base_url"])]
    models_path = "/models" if match[3] else "/v1/models"
    wire = conn.get("wireApi", "responses")
    jobs = [(config, label + " models", base + models_path, config["key"], None, bool(config.get("inside_container") and label == "local"), wire) for label, base in bases]
    if config.get("generate"):
        if conn.get("provider") != "custom":
            raise ValueError("Generation currently supports custom Responses/Chat Completions connections only")
        endpoint = "/chat/completions" if wire == "chat_completions" else "/responses"
        jobs.extend((config, label + " generation", base + endpoint, config["key"], stream, bool(config.get("inside_container") and label == "local"), wire) for (label, base), stream in zip(bases, (False, True)))
    if config.get("direct_upstream"):
        upstream = encrypted["connections"][connection_id]
        if upstream.get("provider") != "custom":
            raise ValueError("Direct upstream probing requires a custom connection")
        validate_url(upstream["baseUrl"])
        account = assigned_account(config, encrypted, connection_id)
        secrets.append(account["apiKey"])
        endpoint = "/chat/completions" if wire == "chat_completions" else "/responses"
        jobs.append((config, "direct upstream", upstream["baseUrl"] + (endpoint if config.get("generate") else "/models"), account["apiKey"], False if config.get("generate") else None, True, wire))
    failed = False
    with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
        futures = [pool.submit(probe, *job) for job in jobs]
        for future in concurrent.futures.as_completed(futures):
            try:
                result = future.result()
                emit(result)
                failed |= not successful(result)
            except Exception as error:
                # Never stringify exceptions carrying subprocess input or state.
                emit({"test": "probe", "error_type": type(error).__name__})
                failed = True
    return 1 if failed else 0


if __name__ == "__main__":
    try:
        sys.exit(main(globals().get("CONFIG") or json.load(sys.stdin)))
    except Exception as error:
        print(json.dumps({"test": "setup", "error_type": type(error).__name__}), flush=True)
        sys.exit(2)
