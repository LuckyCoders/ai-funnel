import json
import hashlib
import subprocess
import unittest
from unittest.mock import patch

from funnel_diagnostics import assigned_account, isolated_state, probe, response_summary, scrub, successful, validate_url


class DiagnosticTests(unittest.TestCase):
    def test_secret_is_stdin_only_and_redirects_are_not_followed(self):
        secret = "test-secret-never-in-argv"
        config = {"timeout": 3, "max_output_tokens": 16, "model": "fixture", "container": "fixture"}
        process = subprocess.CompletedProcess([], 0, '{"status":"completed"}\nFUNNEL_DIAGNOSTICS:200 0.1 0.2', "")
        with patch("funnel_diagnostics.subprocess.run", return_value=process) as run:
            result = probe(config, "fixture", "https://example.com/v1/responses", secret, False)
        args, kwargs = run.call_args
        self.assertNotIn(secret, repr(args))
        self.assertIn(secret, kwargs["input"])
        self.assertNotIn("--location", args[0])
        self.assertEqual(args[0][1], "--disable")
        self.assertEqual(kwargs["timeout"], 13)
        self.assertNotIn(secret, json.dumps(result))
        self.assertTrue(successful(result))

    def test_completion_required_for_responses_stream(self):
        partial = 'data: {"type":"response.created"}\n\n'
        result = {"curl_exit": 0, "http": 200, **response_summary(partial, True)}
        self.assertFalse(successful(result))
        result.update(response_summary(partial + 'data: {"type":"response.completed"}\n\n', True))
        self.assertTrue(successful(result))

    def test_truncated_terminal_sse_event_is_not_success(self):
        stream = 'data: {"type":"response.completed"}\n'
        result = {"curl_exit": 0, "http": 200, **response_summary(stream, True)}
        self.assertFalse(successful(result))

    def test_multiline_sse_and_explicit_incomplete_response(self):
        stream = 'data: {"type":\n' + 'data: "response.incomplete"}\n\n'
        result = {"curl_exit": 0, "http": 200, **response_summary(stream, True)}
        self.assertTrue(result["incomplete"])
        self.assertFalse(successful(result))


    def test_chat_stream_error_overrides_finish(self):
        stream = 'data: {"choices":[{"finish_reason":"stop"}]}\n\ndata: {"error":{"message":"private"}}\n\ndata: [DONE]\n\n'
        result = {"curl_exit": 0, "http": 200, **response_summary(stream, True)}
        self.assertFalse(successful(result))
        self.assertNotIn("private", json.dumps(result))

    def test_html_200_and_transport_timeout_are_failures(self):
        self.assertFalse(successful({"curl_exit": 0, "http": 200, **response_summary("<html>blocked</html>", False)}))
        self.assertFalse(successful({"curl_exit": 28, "http": 200, "response_status": "completed"}))
        self.assertTrue(successful({"curl_exit": 0, "http": 200, "models": []}))

    def test_response_content_and_arbitrary_error_messages_are_not_logged(self):
        body = {"status": "failed", "output": "private prompt", "error": {"code": "denied", "message": "private key"}}
        result = response_summary(json.dumps(body), False)
        self.assertNotIn("private", json.dumps(result))
        self.assertEqual(result["error"], {"code": "denied"})

    def test_reject_credentials_queries_and_control_characters_in_urls(self):
        for value in ["https://user:pass@example.com/v1", "https://example.com/v1?key=secret", "https://example.com/v1\n", "file:///tmp/secret"]:
            with self.subTest(value=value), self.assertRaises(ValueError):
                validate_url(value)
        self.assertEqual(validate_url("https://example.com/v1").hostname, "example.com")

    def test_scrubs_nested_transport_errors(self):
        self.assertEqual(scrub({"items": ["Bearer sensitive"]}, ["sensitive"]), {"items": ["Bearer [redacted]"]})

    def test_isolated_runtime_does_not_copy_oauth_or_unrelated_credentials(self):
        state = {
            "keys": {"one": {"id": "one", "hash": hashlib.sha256(b"fixture").hexdigest(), "grants": [{"connectionId": "target"}, {"connectionId": "other"}]}},
            "connections": {"target": {"provider": "custom", "wireApi": "responses"}, "other": {"credential": "unrelated"}},
            "auths": {"oauth": {"refresh_token": "never-copy"}},
            "sessions": {"private": "never-copy"},
        }
        result = isolated_state({"key": "fixture"}, state, "target")
        self.assertEqual(result["auths"], {})
        self.assertEqual(result["sessions"], {})
        self.assertEqual(list(result["connections"]), ["target"])
        self.assertEqual(result["keys"]["one"]["grants"], [{"connectionId": "target"}])
        self.assertNotIn("never-copy", json.dumps(result))
        self.assertNotIn("unrelated", json.dumps(result))
        self.assertEqual(len(state["keys"]["one"]["grants"]), 2)

    def test_direct_probe_honors_assigned_accounts_and_models(self):
        state = {
            "keys": {"one": {"hash": hashlib.sha256(b"fixture").hexdigest(), "grants": [{"connectionId": "target", "accountIds": ["allowed"], "models": ["permitted"]}]}},
            "connections": {"target": {"customAccounts": [{"id": "outside", "enabled": True}, {"id": "allowed", "enabled": True}]}},
        }
        config = {"key": "fixture", "model": "permitted", "generate": True}
        self.assertEqual(assigned_account(config, state, "target")["id"], "allowed")
        with self.assertRaises(ValueError):
            assigned_account(dict(config, model="forbidden"), state, "target")


if __name__ == "__main__":
    unittest.main()
