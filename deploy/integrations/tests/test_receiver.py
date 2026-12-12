from __future__ import annotations

import base64
import hashlib
import hmac
import io
import json
import sys
import threading
import unittest
import urllib.error
import urllib.request
from http.server import ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch


sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "code"))

import receiver  # noqa: E402


class FakeRedis:
    def __init__(self, responses=None):
        self.responses = list(responses or [])
        self.commands = []

    def execute(self, *parts, **_kwargs):
        self.commands.append(parts)
        return self.responses.pop(0) if self.responses else "PONG"


class FakeEventStore:
    def append(self, _payload):
        return "123-0", False

    def list(self, _after, _count):
        return [{"id": "123-0", "source": "trello"}]


class RedisProtocolTests(unittest.TestCase):
    def test_encodes_resp_command(self):
        encoded = receiver.encode_redis_command("SET", "key", b"value")
        self.assertEqual(encoded, b"*3\r\n$3\r\nSET\r\n$3\r\nkey\r\n$5\r\nvalue\r\n")

    def test_decodes_nested_resp_response(self):
        response = io.BytesIO(b"*3\r\n+OK\r\n:42\r\n$5\r\nhello\r\n")
        self.assertEqual(receiver.read_redis_response(response), ["OK", 42, "hello"])

    def test_raises_on_redis_error(self):
        with self.assertRaisesRegex(receiver.RedisError, "NOAUTH"):
            receiver.read_redis_response(io.BytesIO(b"-NOAUTH denied\r\n"))


class AuthenticationTests(unittest.TestCase):
    def setUp(self):
        self.settings = receiver.Settings(
            webhook_token="path-token",
            trello_app_secret="app-secret",
            trello_callback_url="https://hooks.example/trello/webhook/path-token",
        )

    def test_webhook_path_requires_exact_token(self):
        self.assertTrue(
            receiver.webhook_path_is_valid("/trello/webhook/path-token", self.settings)
        )
        self.assertFalse(receiver.webhook_path_is_valid("/trello/webhook/wrong", self.settings))

    def test_validates_trello_signature(self):
        body = b'{"action":{"id":"123"}}'
        signature = base64.b64encode(
            hmac.new(
                b"app-secret",
                body + self.settings.trello_callback_url.encode(),
                hashlib.sha1,
            ).digest()
        ).decode()
        self.assertTrue(receiver.signature_is_valid(body, signature, self.settings))
        self.assertFalse(receiver.signature_is_valid(body + b" ", signature, self.settings))

    def test_requires_signature_configuration_as_a_pair(self):
        with self.assertRaisesRegex(ValueError, "configured together"):
            receiver.Settings(webhook_token="x", trello_app_secret="secret").validate()

    def test_empty_callback_origin_disables_webhook(self):
        with patch.dict("os.environ", {
            "WEBHOOK_TOKEN": "path-token",
            "TRELLO_APP_SECRET": "app-secret",
            "TRELLO_CALLBACK_ORIGIN": "",
        }, clear=True):
            settings = receiver.Settings.from_environment()
        settings.validate()
        self.assertFalse(receiver.webhook_path_is_valid("/trello/webhook/path-token", settings))
        self.assertFalse(receiver.signature_is_valid(b"{}", None, settings))

    def test_callback_origin_constructs_exact_signed_url(self):
        with patch.dict("os.environ", {
            "WEBHOOK_TOKEN": "path+token",
            "TRELLO_APP_SECRET": "app-secret",
            "TRELLO_CALLBACK_ORIGIN": "https://hooks.example/",
        }, clear=True):
            settings = receiver.Settings.from_environment()
        settings.validate()
        body = b"{}"
        callback_url = "https://hooks.example/trello/webhook/path%2Btoken"
        signature = base64.b64encode(
            hmac.new(b"app-secret", body + callback_url.encode(), hashlib.sha1).digest()
        ).decode()
        self.assertEqual(settings.trello_callback_url, callback_url)
        self.assertTrue(receiver.webhook_path_is_valid("/trello/webhook/path%2Btoken", settings))
        self.assertTrue(receiver.signature_is_valid(body, signature, settings))
        self.assertFalse(receiver.signature_is_valid(body, None, settings))


class EventStoreTests(unittest.TestCase):
    def test_uses_atomic_deduplication_for_action_ids(self):
        redis = FakeRedis([["123-0", 0]])
        store = receiver.TrelloEventStore(redis, receiver.Settings())

        event_id, duplicate = store.append(
            {"action": {"id": "action-1", "type": "updateCard"}, "model": {"id": "board-1"}}
        )

        self.assertEqual((event_id, duplicate), ("123-0", False))
        command = redis.commands[0]
        self.assertEqual(command[0], "EVAL")
        self.assertEqual(command[3], "integrations:dedupe:trello:action-1")
        self.assertEqual(command[4], "integrations:events")

    def test_decodes_stream_payload_json(self):
        entries = [["123-0", ["source", "trello", "payload", '{"ok":true}']]]
        self.assertEqual(
            receiver.decode_stream_entries(entries),
            [{"id": "123-0", "source": "trello", "payload": {"ok": True}}],
        )


class HandlerTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.redis = FakeRedis()
        cls.events = FakeEventStore()
        settings = receiver.Settings(webhook_token="test-token")

        class TestHandler(receiver.Handler):
            def log_message(self, _fmt, *_args):
                pass

        TestHandler.settings = settings
        TestHandler.redis = cls.redis
        TestHandler.events = cls.events
        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), TestHandler)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()
        cls.base_url = f"http://127.0.0.1:{cls.server.server_port}"

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        cls.thread.join()

    def test_trello_head_validation(self):
        request = urllib.request.Request(
            self.base_url + "/trello/webhook/test-token", method="HEAD"
        )
        with urllib.request.urlopen(request) as response:
            self.assertEqual(response.status, 200)

    def test_access_log_redacts_webhook_token(self):
        handler = object.__new__(receiver.Handler)
        handler.path = "/trello/webhook/do-not-log-this"
        handler.command = "POST"
        handler.client_address = ("127.0.0.1", 12345)

        with self.assertLogs(receiver.LOG, level="INFO") as logs:
            handler.log_message("unused", "request", "200")

        output = "\n".join(logs.output)
        self.assertIn("/trello/webhook/<redacted>", output)
        self.assertNotIn("do-not-log-this", output)

    def test_accepts_webhook_and_lists_events(self):
        body = json.dumps({"action": {"id": "action-1"}}).encode()
        request = urllib.request.Request(
            self.base_url + "/trello/webhook/test-token",
            data=body,
            headers={"Content-Type": "application/json"},
        )
        with urllib.request.urlopen(request) as stream:
            response = json.load(stream)
        self.assertEqual(response, {"ok": True, "id": "123-0", "duplicate": False})

        with urllib.request.urlopen(self.base_url + "/events?count=10") as stream:
            response = json.load(stream)
        self.assertEqual(response["events"], [{"id": "123-0", "source": "trello"}])

    def test_rejects_unknown_webhook_path(self):
        request = urllib.request.Request(
            self.base_url + "/trello/webhook/wrong", data=b"{}", method="POST"
        )
        with self.assertRaises(urllib.error.HTTPError) as error:
            urllib.request.urlopen(request)
        self.assertEqual(error.exception.code, 404)
        error.exception.close()


if __name__ == "__main__":
    unittest.main()
