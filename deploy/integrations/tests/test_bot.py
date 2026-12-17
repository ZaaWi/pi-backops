from __future__ import annotations

import io
import json
import sys
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "code"))

import bot  # noqa: E402


class RuntimeConfigTests(unittest.TestCase):
    def test_defaults_when_configmap_is_empty(self):
        config = bot.load_runtime_config({})
        self.assertEqual(config["mode"], "single")
        self.assertEqual(config["backend"], "gateway")
        self.assertEqual(config["gateway-model"], "hybrid-general")
        self.assertIn("system-prompt", config)
        self.assertEqual(config["max-context"], 8)
        self.assertEqual(config["idle-nap-seconds"], 300)
        self.assertEqual(config["response-max-tokens"], 256)
        self.assertEqual(config["history-ttl-seconds"], 86400)
        self.assertTrue(config["knowledge-enabled"])
        self.assertFalse(config["audit-content"])

    def test_configmap_values_override_defaults(self):
        config = bot.load_runtime_config(
            {"mode": "multi", "backend": "ollama", "max-context": "20"}
        )
        self.assertEqual(config["mode"], "multi")
        self.assertEqual(config["backend"], "ollama")
        self.assertEqual(config["max-context"], 20)

    def test_invalid_values_are_clamped_to_defaults(self):
        config = bot.load_runtime_config(
            {"mode": "warp", "backend": "quantum", "max-context": "-3", "idle-nap-seconds": "1"}
        )
        self.assertEqual(config["mode"], "single")
        self.assertEqual(config["backend"], "gateway")
        self.assertEqual(config["max-context"], 1)
        self.assertEqual(config["idle-nap-seconds"], 30)

    def test_allowed_numbers_parsing(self):
        numbers = list(
            bot.parse_allowed_numbers(
                "+15550000001,\n+1 (555) 000-0002 ; 15550000004"
            )
        )
        self.assertIn("+15550000001", numbers)
        self.assertIn("+15550000002", numbers)
        self.assertIn("+15550000004", numbers)
        self.assertNotIn("", numbers)

    def test_allowed_numbers_reject_annotations_and_invalid_lengths(self):
        numbers = list(
            bot.parse_allowed_numbers(
                "call +15550000001; +1234567; +1234567890123456"
            )
        )
        self.assertEqual(numbers, [])

    def test_structured_allowed_senders_document(self):
        raw = json.dumps(
            {
                "version": 1,
                "senders": [
                    {"id": "one", "label": "Owner", "number": "+15550000001", "enabled": True},
                    {"id": "two", "label": "Paused", "number": "+15550000002", "enabled": False},
                    {"id": "bad", "number": "not-a-number", "enabled": True},
                ],
            }
        )
        self.assertEqual(bot.parse_allowed_senders_document(raw), ["+15550000001"])

    def test_structured_allowed_senders_rejects_unknown_version(self):
        with self.assertRaises(ValueError):
            bot.parse_allowed_senders_document('{"version":2,"senders":[]}')

    def test_privacy_setting_normalises_to_bool(self):
        self.assertTrue(bot.load_runtime_config({"audit-content": "yes"})["audit-content"])
        self.assertFalse(bot.load_runtime_config({"audit-content": "no"})["audit-content"])

    def test_refresh_reads_allowlist_from_secret_without_restart(self):
        runtime = bot.RuntimeConfig(bot.Settings(signal_account="+15550000001"))
        runtime._token = "test-token"

        def fake_request(_token, _context, _method, path, **_kwargs):
            if path.endswith("/configmaps/signal-bot-config"):
                return {"data": {"backend": "opencode"}}
            if path.endswith("/secrets/signal-bot-runtime"):
                encoded = bot.base64.b64encode(b"+15550000002,+15550000003").decode()
                return {"data": {"allowed-numbers": encoded}}
            raise AssertionError(path)

        with mock.patch.object(bot.os.path, "exists", return_value=True), mock.patch.object(
            bot, "k8s_request", side_effect=fake_request
        ):
            runtime.refresh()

        self.assertEqual(runtime.config["allowed"], ["+15550000002", "+15550000003"])
        self.assertEqual(runtime.revision, 1)

    def test_refresh_reads_structured_senders_and_hot_account(self):
        runtime = bot.RuntimeConfig(bot.Settings(signal_account="+15550000001"))
        runtime._token = "test-token"
        document = json.dumps(
            {
                "version": 1,
                "senders": [
                    {"id": "owner", "label": "Owner", "number": "+15550000003", "enabled": True}
                ],
            }
        )

        def fake_request(_token, _context, _method, path, **_kwargs):
            if "/configmaps/" in path:
                return {"data": {}}
            return {
                "data": {
                    "allowed-senders.json": bot.base64.b64encode(document.encode()).decode(),
                    "signal-account": bot.base64.b64encode(b"+15550000009").decode(),
                }
            }

        with mock.patch.object(bot.os.path, "exists", return_value=True), mock.patch.object(
            bot, "k8s_request", side_effect=fake_request
        ):
            runtime.refresh()

        self.assertEqual(runtime.config["allowed"], ["+15550000003"])
        self.assertEqual(runtime.signal_account, "+15550000009")
        self.assertEqual(runtime.revision, 1)

    def test_refresh_reads_gateway_key_without_restart(self):
        runtime = bot.RuntimeConfig(bot.Settings(signal_account="+15550000001"))
        runtime._token = "test-token"

        def fake_request(_token, _context, _method, path, **_kwargs):
            if "/configmaps/" in path:
                return {"data": {}}
            return {
                "data": {
                    "gateway-api-key": bot.base64.b64encode(b"sk-signal").decode(),
                }
            }

        with mock.patch.object(bot.os.path, "exists", return_value=True), mock.patch.object(
            bot, "k8s_request", side_effect=fake_request
        ):
            runtime.refresh()

        self.assertEqual(runtime.gateway_api_key, "sk-signal")
        self.assertEqual(runtime.revision, 1)

    def test_refresh_retains_last_allowlist_on_transient_secret_error(self):
        runtime = bot.RuntimeConfig(
            bot.Settings(signal_account="+15550000001", allowed_numbers_extra="+15550000002")
        )
        runtime._token = "test-token"

        def fake_request(_token, _context, _method, path, **_kwargs):
            if "/configmaps/" in path:
                return {"data": {}}
            raise bot.urllib.error.URLError("temporary failure")

        with mock.patch.object(bot.os.path, "exists", return_value=True), mock.patch.object(
            bot, "k8s_request", side_effect=fake_request
        ):
            runtime.refresh()

        self.assertEqual(runtime.config["allowed"], ["+15550000002"])


class EnvelopeTests(unittest.TestCase):
    def test_standard_message(self):
        event = bot.parse_envelope(
            json.dumps(
                {
                    "account": "+15550000001",
                    "envelope": {
                        "source": "+15550000002",
                        "timestamp": 123456789,
                        "dataMessage": {"message": "hello there"},
                    },
                }
            )
        )
        self.assertEqual(event["source"], "+15550000002")
        self.assertEqual(event["text"], "hello there")
        self.assertEqual(event["timestamp"], 123456789)
        self.assertFalse(event["group"])

    def test_source_number_fallback(self):
        event = bot.parse_envelope(
            json.dumps(
                {
                    "envelope": {
                        "source": "some-uuid",
                        "sourceNumber": "+15550000003",
                        "dataMessage": {"message": "hi"},
                    }
                }
            )
        )
        self.assertEqual(event["source"], "+15550000003")

    def test_sync_and_group_messages_are_flagged(self):
        sync = bot.parse_envelope(json.dumps({"envelope": {"syncMessage": {}}}))
        self.assertTrue(sync["group"])
        group = bot.parse_envelope(
            json.dumps(
                {
                    "envelope": {
                        "source": "+123",
                        "dataMessage": {"message": "x", "groupV2": {"groupId": "abc"}},
                    }
                }
            )
        )
        self.assertTrue(group["group"])

    def test_self_talk_sync_message_is_surfaced(self):
        event = bot.parse_envelope(
            json.dumps(
                {
                    "account": "+15550000001",
                    "envelope": {
                        "syncMessage": {
                            "sentMessage": {
                                "message": "hello me",
                                "destination": "+15550000001",
                                "timestamp": 555,
                            }
                        }
                    },
                }
            ),
            account="+15550000001",
        )
        self.assertEqual(event["source"], "+15550000001")
        self.assertEqual(event["text"], "hello me")
        self.assertTrue(event["self"])
        self.assertFalse(event["group"])

    def test_sync_echo_forwarded_to_other_number_is_dropped(self):
        event = bot.parse_envelope(
            json.dumps(
                {
                    "envelope": {
                        "syncMessage": {
                            "sentMessage": {"message": "hi", "destination": "+999"}
                        }
                    }
                }
            ),
            account="+15550000001",
        )
        self.assertTrue(event["group"])
        self.assertFalse(event["self"])

    def test_self_talk_requires_the_account_number_to_compare(self):
        event = bot.parse_envelope(
            json.dumps(
                {
                    "envelope": {
                        "syncMessage": {
                            "sentMessage": {"message": "hi", "destination": "+15550000001"}
                        }
                    }
                }
            )
        )
        self.assertTrue(event["group"])

    def test_unparseable_and_empty(self):
        self.assertIsNone(bot.parse_envelope("not json"))
        event = bot.parse_envelope(json.dumps({"envelope": {"dataMessage": {}}}))
        self.assertEqual(event["text"], "")
        self.assertEqual(event["source"], "")


class WebSocketFrameTests(unittest.TestCase):
    def test_masked_roundtrip_small_payload(self):
        payload = b"hello"
        frame = bot.encode_frame(0x1, payload, mask_key=b"\x00\x01\x02\x03")
        fin, opcode, decoded = bot.parse_frame(frame)
        self.assertTrue(fin)
        self.assertEqual(opcode, 0x1)
        self.assertEqual(decoded, payload)

    def test_extended_length_roundtrip(self):
        payload = bytes(range(256)) * 2  # 512 bytes, uses the 126 length code
        frame = bot.encode_frame(0x2, payload, mask_key=b"\xAA\xBB\xCC\xDD")
        fin, opcode, decoded = bot.parse_frame(frame)
        self.assertTrue(fin)
        self.assertEqual(opcode, 0x2)
        self.assertEqual(decoded, payload)

    def test_unmasked_server_frame(self):
        payload = b"greetings from the server"
        frame = bot.encode_frame(0x1, payload, mask_key=None)
        fin, opcode, decoded = bot.parse_frame(frame)
        self.assertEqual((fin, opcode), (True, 0x1))
        self.assertEqual(decoded, payload)

    def test_truncated_frame_raises(self):
        with self.assertRaises(ValueError):
            bot.parse_frame(b"\x81\x7d\x00\x06")

    def test_secure_websocket_wraps_tls_and_closes_socket(self):
        class FakeSocket:
            def __init__(self):
                self.request = b""
                self.responded = False
                self.closed = False

            def settimeout(self, _timeout):
                pass

            def sendall(self, data):
                self.request += data

            def recv(self, _size):
                if self.responded:
                    return b""
                self.responded = True
                request = self.request.decode("iso-8859-1")
                key_line = next(
                    line for line in request.splitlines()
                    if line.lower().startswith("sec-websocket-key:")
                )
                key = key_line.split(":", 1)[1].strip()
                accept = bot.base64.b64encode(
                    bot.hashlib.sha1((key + bot.WS_GUID).encode()).digest()
                ).decode()
                return (
                    "HTTP/1.1 101 Switching Protocols\r\n"
                    f"Sec-WebSocket-Accept: {accept}\r\n\r\n"
                ).encode("iso-8859-1")

            def close(self):
                self.closed = True

        class FakeContext:
            def __init__(self):
                self.server_hostname = None

            def wrap_socket(self, connection, server_hostname):
                self.server_hostname = server_hostname
                return connection

        connection = FakeSocket()
        context = FakeContext()
        with (
            mock.patch.object(bot.socket, "create_connection", return_value=connection),
            mock.patch.object(bot.ssl, "create_default_context", return_value=context),
        ):
            websocket = bot.WebSocket("wss://signal.example.test/receive")
            websocket.connect()
            websocket.close()

        self.assertEqual(context.server_hostname, "signal.example.test")
        self.assertTrue(connection.closed)


class RedisWireTests(unittest.TestCase):
    def test_command_encoding(self):
        encoded = bot.encode_redis_command("SET", "k", b"v")
        self.assertEqual(encoded, b"*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$1\r\nv\r\n")

    def test_response_decoding(self):
        stream = io.BytesIO(b"*3\r\n+OK\r\n:42\r\n$5\r\nhello\r\n")
        self.assertEqual(bot.read_redis_response(stream), ["OK", 42, "hello"])

    def test_error_response_raises(self):
        with self.assertRaisesRegex(bot.RedisError, "NOAUTH"):
            bot.read_redis_response(io.BytesIO(b"-NOAUTH denied\r\n"))


class ConversationStoreTests(unittest.TestCase):
    class FakeRedis:
        def __init__(self):
            self.values = {}
            self.commands = []

        def execute(self, *parts):
            self.commands.append(parts)
            if parts[0] == "GET":
                return self.values.get(parts[1])
            if parts[0] == "SET":
                self.values[parts[1]] = parts[2]
                return "OK"
            raise AssertionError(parts)

    def test_history_is_bounded_persistent_and_sender_key_is_hashed(self):
        redis = self.FakeRedis()
        store = bot.ConversationStore(redis, ttl_seconds=600)
        store.append("+15550000001", "one", "first", max_turns=1)
        store.append("+15550000001", "two", "second", max_turns=1)

        restored = bot.ConversationStore(redis, ttl_seconds=600)
        self.assertEqual(
            restored.load("+15550000001", max_turns=1),
            [
                {"role": "user", "content": "two"},
                {"role": "assistant", "content": "second"},
            ],
        )
        redis_key = redis.commands[0][1]
        self.assertNotIn("15550000001", redis_key)
        self.assertIn(("EX", 600), [command[-2:] for command in redis.commands if command[0] == "SET"])

    def test_memory_fallback_works_without_redis(self):
        store = bot.ConversationStore(None, ttl_seconds=600)
        store.append("sender", "hello", "hi", max_turns=2)
        self.assertEqual(len(store.load("sender", max_turns=2)), 2)

    def test_clear_forgets_memory_and_persisted_history(self):
        redis = self.FakeRedis()
        store = bot.ConversationStore(redis, ttl_seconds=600)
        store.append("sender", "hello", "hi", max_turns=2)
        store.clear("sender")

        self.assertEqual(store.load("sender", max_turns=2), [])
        set_commands = [command for command in redis.commands if command[0] == "SET"]
        self.assertEqual(set_commands[-1][2], "[]")

    def test_failed_persistent_clear_does_not_resurrect_old_history(self):
        class FailingClearRedis(self.FakeRedis):
            def execute(self, *parts):
                if parts[0] == "SET" and parts[2] == "[]":
                    self.commands.append(parts)
                    raise OSError("redis unavailable")
                return super().execute(*parts)

        redis = FailingClearRedis()
        store = bot.ConversationStore(redis, ttl_seconds=600)
        store.append("sender", "old question", "old answer", max_turns=2)
        store.clear("sender")

        self.assertEqual(store.load("sender", max_turns=2), [])

    def test_character_budget_drops_complete_oldest_turns_and_uses_hot_ttl(self):
        redis = self.FakeRedis()
        store = bot.ConversationStore(redis, ttl_seconds=600)
        store.append("sender", "12345", "abcde", max_turns=3)
        store.append(
            "sender",
            "67890",
            "fghij",
            max_turns=3,
            max_chars=10,
            ttl_seconds=1200,
        )

        self.assertEqual(
            store.load("sender", max_turns=3, max_chars=10),
            [
                {"role": "user", "content": "67890"},
                {"role": "assistant", "content": "fghij"},
            ],
        )
        set_commands = [command for command in redis.commands if command[0] == "SET"]
        self.assertEqual(set_commands[-1][-2:], ("EX", 1200))


class ChunkTests(unittest.TestCase):
    def test_empty_text(self):
        self.assertEqual(bot.chunk_text(""), [])

    def test_short_text(self):
        self.assertEqual(bot.chunk_text("short", size=10), ["short"])

    def test_long_text_is_split(self):
        text = "a" * 5000
        chunks = bot.chunk_text(text, size=2000)
        self.assertEqual(chunks, ["a" * 2000, "a" * 2000, "a" * 1000])
        self.assertTrue(all(len(chunk) <= 2000 for chunk in chunks))

    def test_chunk_limit_truncates_safely(self):
        chunks = bot.chunk_text("a" * 100, size=50, max_chunks=1)
        self.assertEqual(len(chunks), 1)
        self.assertLessEqual(len(chunks[0]), 50)
        self.assertIn("truncated", chunks[0])


class KnowledgeTests(unittest.TestCase):
    class FixedKnowledge(bot.ReportKnowledge):
        def snapshot(self):
            return {
                "status": {
                    "mqtt_connected": True,
                    "sensors": {
                        "dht11": {"last_seen": 1700000000, "stale": False},
                        "ldr": {"last_seen": 1700000001, "stale": False},
                        "scale": {"last_seen": 0, "stale": True},
                    },
                },
                "state": {
                    "dht11": {
                        "temp_c": 24.9,
                        "humidity_pct": 38,
                        "ts": 1700000000,
                    },
                    "ldr": {"analog": 218, "ts": 1700000001},
                },
                "messages": [
                    {
                        "timestamp": 1700000002,
                        "title": "Internet",
                        "message": "Connection was stable",
                        "desc": "No packet loss",
                    }
                ],
            }

    def test_hot_disable_skips_knowledge_lookup(self):
        settings = bot.Settings(signal_account="+15550000001")
        runtime = type(
            "Runtime",
            (),
            {"config": bot.load_runtime_config({"knowledge-enabled": "false"})},
        )()
        knowledge = bot.ReportKnowledge(settings, runtime)
        knowledge.snapshot = lambda: self.fail("disabled knowledge must not fetch")

        self.assertIsNone(knowledge.direct_answer("current room temperature"))
        self.assertEqual(knowledge.context("what is the current room temperature"), "")

    def fixed_knowledge(self):
        return self.FixedKnowledge(bot.Settings(signal_account="+15550000001"))

    def test_general_question_skips_report_api(self):
        self.assertFalse(bot.needs_report_knowledge("What is the capital of Japan?"))
        self.assertTrue(bot.needs_report_knowledge("What is the latest system report?"))
        self.assertTrue(bot.needs_report_knowledge("How is the room temperature?"))

    def test_selects_recent_and_question_relevant_reports(self):
        messages = [
            {
                "timestamp": 200 - index,
                "title": "Routine",
                "message": f"entry {index}",
                "desc": "normal",
            }
            for index in range(12)
        ]
        messages.append(
            {
                "timestamp": 10,
                "title": "Internet",
                "message": "4G latency was high",
                "desc": "network report",
            }
        )
        selected = bot.select_report_messages(messages, "How was the internet?", 8)
        self.assertEqual(len(selected), 8)
        self.assertTrue(any(item["title"] == "Internet" for item in selected))
        self.assertEqual(
            selected,
            sorted(selected, key=lambda item: item["timestamp"], reverse=True),
        )

    def test_compact_report_adds_readable_utc_time_and_limits_text(self):
        compact = bot.compact_report(
            {"timestamp": 0, "title": "x" * 200, "message": "ok", "desc": "fine"}
        )
        self.assertLessEqual(len(compact["title"]), 80)
        self.assertEqual(compact["message"], "ok")

    def test_backend_includes_knowledge_in_system_message(self):
        class FakeKnowledge:
            def context(self, _query):
                return "KNOWN REPORT DATA"

        settings = bot.Settings(signal_account="+15550000001")
        runtime = type("Runtime", (), {"config": bot.load_runtime_config({})})()
        backend = bot.Backend(settings, runtime, None, FakeKnowledge())
        messages = backend.context_messages("sender", "question")
        self.assertIn("KNOWN REPORT DATA", messages[0]["content"])
        self.assertEqual(messages[-1]["content"], "question")

    def test_title_match_outweighs_incidental_detail_match(self):
        reports = [
            {
                "timestamp": 20,
                "title": "Routine",
                "message": "normal",
                "desc": "internet was mentioned once",
            },
            {
                "timestamp": 10,
                "title": "Internet",
                "message": "latency increased",
                "desc": "network report",
            },
        ]
        selected = bot.select_report_messages(reports, "internet", 1)
        self.assertEqual(selected[0]["title"], "Internet")

    def test_context_payload_remains_valid_json_with_large_sensor_state(self):
        class LargeKnowledge(bot.ReportKnowledge):
            def snapshot(self):
                return {
                    "status": {"ok": True, "padding": "x" * 5000},
                    "state": {
                        f"sensor-{index}": {"value": "y" * 1000}
                        for index in range(30)
                    },
                    "messages": [
                        {
                            "timestamp": 1,
                            "title": "Sensors",
                            "message": "normal",
                            "desc": "z" * 1000,
                        }
                    ],
                }

        settings = bot.Settings(
            signal_account="+15550000001", knowledge_max_chars=1024
        )
        context = LargeKnowledge(settings).context("current sensor status")
        encoded = context.splitlines()[1]
        self.assertLessEqual(len(encoded), 1024)
        self.assertIsInstance(json.loads(encoded), dict)

    def test_direct_live_answers_avoid_model_inference(self):
        knowledge = self.fixed_knowledge()
        self.assertIn("24.9°C", knowledge.direct_answer("current room temperature"))
        self.assertIn("38%", knowledge.direct_answer("what is the humidity?"))
        self.assertIn("218 analog", knowledge.direct_answer("light reading now"))
        self.assertEqual(
            knowledge.direct_answer("is mqtt connected?"), "MQTT is connected."
        )

    def test_direct_status_and_latest_report_answers(self):
        knowledge = self.fixed_knowledge()
        status = knowledge.direct_answer("sensor status")
        self.assertIn("dht11, ldr", status)
        self.assertIn("scale", status)
        report = knowledge.direct_answer("latest internet report")
        self.assertIn("Connection was stable", report)
        self.assertIn("No packet loss", report)

    def test_historical_and_explanatory_queries_still_use_the_model(self):
        knowledge = self.fixed_knowledge()
        self.assertIsNone(knowledge.direct_answer("temperature two hours ago"))
        self.assertIsNone(knowledge.direct_answer("explain how temperature sensors work"))
        self.assertIsNone(knowledge.direct_answer("summarize the latest reports"))

    def test_report_question_routing_evaluation_set(self):
        cases_path = (
            Path(__file__).resolve().parents[1]
            / "evals"
            / "report_questions.json"
        )
        cases = json.loads(cases_path.read_text(encoding="utf-8"))
        knowledge = self.fixed_knowledge()
        for case in cases:
            with self.subTest(query=case["query"]):
                answer = knowledge.direct_answer(case["query"])
                if case["route"] == "direct":
                    self.assertIsNotNone(answer)
                    self.assertIn(case["contains"], answer)
                else:
                    self.assertIsNone(answer)


class ScaleControllerTests(unittest.TestCase):
    def test_active_request_prevents_nap(self):
        controller = bot.ScaleController(bot.Settings(signal_account="+15550000001"))
        patched = []
        controller._patch_replicas = patched.append
        controller.woken = True
        controller.last_activity = 0
        controller.request_started()
        controller.maybe_nap(30)
        self.assertEqual(patched, [])
        controller.request_finished()
        self.assertEqual(controller.active_requests, 0)

    def test_disabled_scaling_never_touches_kubernetes(self):
        controller = bot.ScaleController(
            bot.Settings(
                signal_account="+15550000001",
                manage_llm_scaling=False,
            )
        )
        patched = []
        controller._patch_replicas = patched.append
        controller._is_ready = lambda: self.fail("readiness should not be queried")

        controller.ensure_up()
        controller.woken = True
        controller.last_activity = 0
        controller.maybe_nap(30)

        self.assertEqual(patched, [])


class SettingsTests(unittest.TestCase):
    def test_manage_scaling_environment_flag(self):
        original = bot.os.environ.get("LLM_MANAGE_SCALING")
        try:
            bot.os.environ["LLM_MANAGE_SCALING"] = "false"
            self.assertFalse(bot.Settings.from_environment().manage_llm_scaling)
            bot.os.environ["LLM_MANAGE_SCALING"] = "yes"
            self.assertTrue(bot.Settings.from_environment().manage_llm_scaling)
        finally:
            if original is None:
                bot.os.environ.pop("LLM_MANAGE_SCALING", None)
            else:
                bot.os.environ["LLM_MANAGE_SCALING"] = original

    def test_self_talk_normalises_to_bool(self):
        self.assertTrue(bot.load_runtime_config({"self-talk": "true"})["self-talk"])
        self.assertTrue(bot.load_runtime_config({"self-talk": "on"})["self-talk"])
        self.assertFalse(bot.load_runtime_config({"self-talk": "false"})["self-talk"])
        self.assertFalse(bot.load_runtime_config({})["self-talk"])

    def test_outbound_registry_tracks_sent_timestamps(self):
        configured = bot.Bot(bot.Settings(signal_account="+15550000001"))
        configured._record_outbound([111, 222])
        self.assertTrue(configured._is_outbound(111))
        self.assertTrue(configured._is_outbound(222))
        self.assertFalse(configured._is_outbound(333))
        self.assertFalse(configured._is_outbound("not-a-number"))

    def test_validate_requires_account(self):
        with self.assertRaises(ValueError):
            bot.Settings(signal_account="").validate()

    def test_validate_accepts_configured_account(self):
        bot.Settings(signal_account="+15550000001").validate()

    def test_receive_url_uses_websocket_scheme(self):
        settings = bot.Settings(
            signal_account="+15550000001",
            signal_api_url="http://signal-api.integrations.svc.cluster.local:8080",
        )
        self.assertEqual(
            bot.Bot(settings).receive_url(),
            "ws://signal-api.integrations.svc.cluster.local:8080/v1/receive/+15550000001",
        )
        settings.signal_api_url = "https://example.test"
        self.assertEqual(
            bot.Bot(settings).receive_url(),
            "wss://example.test/v1/receive/+15550000001",
        )

    def test_backend_survives_unrelated_config_revision(self):
        configured = bot.Bot(bot.Settings(signal_account="+15550000001"))
        first = configured._get_backend()
        with configured.runtime._lock:
            configured.runtime._config["system-prompt"] = "changed"
            configured.runtime._revision += 1
        self.assertIs(configured._get_backend(), first)

    def test_bounded_queue_drops_instead_of_blocking(self):
        configured = bot.Bot(
            bot.Settings(signal_account="+15550000001", message_queue_size=1)
        )
        configured.enqueue_envelope("first")
        configured.enqueue_envelope("second")
        self.assertEqual(configured._message_queue.qsize(), 1)
        self.assertEqual(
            configured.metrics.snapshot()["signal_messages_dropped_total"], 1
        )

    def test_ai_commands(self):
        configured = bot.Bot(bot.Settings(signal_account="+15550000001"))
        config = bot.load_runtime_config({})
        tasks = [{"id": 7, "name": "daily check", "runner": "chat"}]
        with mock.patch.object(bot, "ai_request", side_effect=[tasks, tasks, [31]]) as api:
            self.assertIn("daily check", configured._command_reply("sender", "/ai_tasks", config)[1])
            self.assertIn("#31", configured._command_reply("sender", "/run daily check", config)[1])
            api.assert_called_with("tasks/7/run", "POST")
        tasks[0]["runner"] = "agent"
        config["agent-enabled"] = False
        with mock.patch.object(bot, "ai_request", return_value=tasks) as api:
            self.assertIn("disabled", configured._command_reply("sender", "/run 7", config)[1])
            api.assert_called_once_with("tasks")

    def test_local_commands_do_not_require_a_backend(self):
        configured = bot.Bot(bot.Settings(signal_account="+15550000001"))
        config = bot.load_runtime_config(
            {
                "backend": "gateway",
                "gateway-model": "hybrid-general",
                "mode": "multi",
            }
        )

        name, help_reply = configured._command_reply("sender", "/help", config)
        self.assertEqual(name, "/help")
        self.assertIn("/reset", help_reply)
        with mock.patch.object(bot, "labops_request", return_value={}):
            name, status_reply = configured._command_reply("sender", "/status", config)
        self.assertEqual(name, "/status")
        self.assertIn("gateway via hybrid-general", status_reply)
        self.assertIn("Agent mode: enabled", status_reply)
        self.assertIsNone(configured._backend)

    def test_agent_command_is_explicit_and_can_be_disabled(self):
        configured = bot.Bot(bot.Settings(signal_account="+15550000001"))
        enabled = bot.load_runtime_config({"agent-enabled": "true"})
        self.assertEqual(
            configured._agent_task("/agent inspect this", enabled), "inspect this"
        )
        self.assertIsNone(configured._command_reply("sender", "/agent inspect this", enabled))
        name, usage = configured._command_reply("sender", "/agent", enabled)
        self.assertEqual(name, "/agent")
        self.assertIn("Usage:", usage)

        disabled = bot.load_runtime_config({"agent-enabled": "false"})
        self.assertIsNone(configured._agent_task("/agent inspect this", disabled))
        name, reply = configured._command_reply(
            "sender", "/agent inspect this", disabled
        )
        self.assertEqual(name, "/agent")
        self.assertIn("disabled", reply)

    def test_reset_clears_history_and_live_backend_session(self):
        configured = bot.Bot(bot.Settings(signal_account="+15550000001"))
        configured.conversations = bot.ConversationStore(None, ttl_seconds=600)
        configured.conversations.append("sender", "hello", "hi", max_turns=2)

        class RecordingBackend:
            def __init__(self):
                self.discarded = []

            def discard_session(self, source):
                self.discarded.append(source)

        backend = RecordingBackend()
        configured._backend = backend
        name, reply = configured._command_reply(
            "sender", "/reset", bot.load_runtime_config({})
        )

        self.assertEqual(name, "/reset")
        self.assertIn("starts fresh", reply)
        self.assertEqual(configured.conversations.load("sender", 2), [])
        self.assertEqual(backend.discarded, ["sender"])

    def test_dedupe_key_does_not_contain_phone_number(self):
        configured = bot.Bot(bot.Settings(signal_account="+15550000001"))
        keys = []

        class RecordingRedis:
            def dedupe(self, key):
                keys.append(key)
                return False

        configured.redis = RecordingRedis()
        with configured.runtime._lock:
            configured.runtime._config["allowed"] = ["+15550000002"]
        configured.process_envelope(
            json.dumps(
                {
                    "envelope": {
                        "sourceNumber": "+15550000002",
                        "timestamp": 123,
                        "dataMessage": {"message": "hello"},
                    }
                }
            )
        )

        self.assertEqual(len(keys), 1)
        self.assertNotIn("15550000002", keys[0])

    def test_unauthorized_sender_is_silently_dropped(self):
        configured = bot.Bot(bot.Settings(signal_account="+15550000001"))
        audits = []

        class RecordingRedis:
            def dedupe(self, _key):
                return True

            def audit(self, events):
                audits.extend(events)

        configured.redis = RecordingRedis()
        raw = json.dumps(
            {
                "envelope": {
                    "sourceNumber": "+15550000002",
                    "timestamp": 123,
                    "dataMessage": {"message": "hello"},
                }
            }
        )
        with mock.patch.object(
            bot, "signal_send", side_effect=AssertionError("must not reply")
        ):
            configured.process_envelope(raw)

        self.assertEqual(audits[0]["event"], "denied")
        self.assertEqual(
            configured.metrics.snapshot()["signal_messages_denied_total"], 1
        )

    def test_ready_endpoint_follows_websocket_connection(self):
        configured = bot.Bot(bot.Settings(signal_account="+15550000001"))
        handler = object.__new__(bot.HealthHandler)
        handler.bot = configured
        handler.path = "/readyz"
        responses = []
        handler._json = lambda status, payload: responses.append((status, payload))

        handler.do_GET()
        configured._ws_connected.set()
        handler.do_GET()

        self.assertEqual(responses[0], (503, {"ok": False, "ws": False}))
        self.assertEqual(responses[1], (200, {"ok": True, "ws": True}))


class OpenCodeGatewayModelTests(unittest.TestCase):
    def test_gateway_model_defaults_to_governed_alias(self):
        self.assertEqual(bot.load_runtime_config({})["gateway-model"], "hybrid-general")

    def test_gateway_model_override_flows_through_config(self):
        config = bot.load_runtime_config({"gateway-model": "hybrid-general"})
        self.assertEqual(config["gateway-model"], "hybrid-general")

    def _backend(self, config_overrides, responses):
        class FakeKnowledge:
            def context(self, _query):
                return ""

        calls = []
        config = bot.load_runtime_config(config_overrides)

        class RecordingBackend(bot.OpenCodeBackend):
            def _request(self, method, path, data=None):
                calls.append((method, path, data))
                response = responses.pop(0)
                if isinstance(response, Exception):
                    raise response
                return dict(response)

        backend = RecordingBackend(
            bot.Settings(signal_account="+15550000001"),
            type("Runtime", (), {"config": config})(),
            None,
            FakeKnowledge(),
        )
        return backend, calls

    def test_session_body_omits_model_by_default(self):
        backend, _ = self._backend({}, [{"id": "s-1"}])
        self.assertEqual(backend._session_body(None), {"title": "signal-bot"})

    def test_session_body_pins_gateway_alias_when_configured(self):
        backend, _ = self._backend({}, [{"id": "s-1"}])
        self.assertEqual(
            backend._session_body("hybrid-general"),
            {"title": "signal-bot", "model": {"providerID": "gateway", "id": "hybrid-general"}},
        )

    def test_ask_creates_session_with_gateway_model(self):
        backend, calls = self._backend(
            {"agent-gateway-model": "hybrid-general", "mode": "single"},
            [{"id": "s-1"}, {"parts": [{"type": "text", "text": "hi"}]}],
        )
        reply = backend._ask("sender", "hello")
        session_call = calls[0]
        self.assertEqual(session_call[1], "/session")
        self.assertEqual(
            session_call[2]["model"], {"providerID": "gateway", "id": "hybrid-general"}
        )
        self.assertEqual(reply, "hi")

    def test_ask_reuses_sessions_until_gateway_model_changes(self):
        backend, calls = self._backend(
            {"agent-gateway-model": "hybrid-general", "mode": "multi"},
            [
                {"id": "s-1"},
                {"parts": [{"type": "text", "text": "first"}]},
            ],
        )
        backend._ask("sender", "one")

        def record(self, method, path, data=None):
            calls.append((method, path, data))
            return {"id": "s-reused", "parts": [{"type": "text", "text": "two"}]}

        backend._request = lambda *a, **k: record(None, *a, **k)
        backend._ask("sender", "two")
        session_posts = [c for c in calls if c[1] == "/session"]
        self.assertEqual(len(session_posts), 1)
        backend.runtime.config["agent-gateway-model"] = "test-1"
        backend._ask("sender", "three")
        session_posts = [c for c in calls if c[1] == "/session"]
        self.assertEqual(len(session_posts), 2)
        self.assertEqual(
            session_posts[1][2]["model"], {"providerID": "gateway", "id": "test-1"}
        )

    def test_missing_cached_session_is_recreated_once(self):
        backend, calls = self._backend(
            {"backend": "opencode", "mode": "multi"},
            [
                {"id": "s-1"},
                {"parts": [{"type": "text", "text": "first"}]},
                bot.OpenCodeRequestError(404, "session not found"),
                {"id": "s-2"},
                {"parts": [{"type": "text", "text": "second"}]},
            ],
        )

        self.assertEqual(backend._ask("sender", "one"), "first")
        self.assertEqual(backend._ask("sender", "two"), "second")
        session_posts = [call for call in calls if call[1] == "/session"]
        self.assertEqual(len(session_posts), 2)

    def test_switching_conversation_mode_discards_cached_sessions(self):
        backend, calls = self._backend(
            {"backend": "opencode", "mode": "multi"},
            [
                {"id": "multi-1"},
                {"parts": [{"type": "text", "text": "first"}]},
                {"id": "single-1"},
                {"parts": [{"type": "text", "text": "second"}]},
                {"id": "multi-2"},
                {"parts": [{"type": "text", "text": "third"}]},
            ],
        )

        backend._ask("sender", "one")
        backend.runtime.config["mode"] = "single"
        backend._ask("sender", "two")
        backend.runtime.config["mode"] = "multi"
        backend._ask("sender", "three")

        session_posts = [call for call in calls if call[1] == "/session"]
        self.assertEqual(len(session_posts), 3)

    def test_structured_provider_error_is_reported(self):
        backend, _ = self._backend(
            {"backend": "opencode", "mode": "single"},
            [
                {"id": "s-1"},
                {
                    "info": {
                        "role": "assistant",
                        "error": {
                            "name": "APIError",
                            "data": {
                                "message": "provider authentication failed\nstatus 401",
                                "responseHeaders": {"authorization": "secret"},
                            },
                        },
                    },
                    "parts": [],
                },
            ],
        )

        with self.assertRaisesRegex(
            RuntimeError, "provider authentication failed status 401"
        ) as raised:
            backend._ask("sender", "hello")
        self.assertNotIn("authorization", str(raised.exception))
        self.assertNotIn("secret", str(raised.exception))


class DirectGatewayBackendTests(unittest.TestCase):
    def _backend(self, overrides=None):
        class FakeKnowledge:
            def context(self, _query):
                return ""

        config = bot.load_runtime_config(overrides or {})
        runtime = type(
            "Runtime",
            (),
            {"config": config, "gateway_api_key": "sk-signal-test"},
        )()
        return bot.GatewayBackend(
            bot.Settings(signal_account="+15550000001"),
            runtime,
            None,
            FakeKnowledge(),
        )

    def test_direct_chat_sends_bounded_openai_request(self):
        backend = self._backend(
            {
                "gateway-model": "hybrid-general",
                "response-max-tokens": "128",
                "temperature": "0.3",
                "chat-timeout-seconds": "42",
            }
        )
        response = mock.MagicMock()
        response.__enter__.return_value.read.return_value = json.dumps(
            {"choices": [{"message": {"content": "Hello"}}]}
        ).encode()
        with mock.patch.object(bot.urllib.request, "urlopen", return_value=response) as call:
            self.assertEqual(backend.chat("sender", "Hi"), "Hello")

        request = call.call_args.args[0]
        payload = json.loads(request.data)
        self.assertEqual(payload["model"], "hybrid-general")
        self.assertEqual(payload["max_tokens"], 128)
        self.assertEqual(payload["temperature"], 0.3)
        self.assertEqual(len(payload["messages"]), 2)
        self.assertNotIn("tools", payload)
        self.assertEqual(call.call_args.kwargs["timeout"], 42)
        self.assertEqual(request.get_header("Authorization"), "Bearer sk-signal-test")

    def test_missing_gateway_credential_fails_before_network(self):
        backend = self._backend()
        backend.runtime.gateway_api_key = ""
        with mock.patch.object(
            bot.urllib.request, "urlopen", side_effect=AssertionError("no network")
        ):
            with self.assertRaisesRegex(RuntimeError, "credential is not configured"):
                backend.chat("sender", "Hi")

    def test_normal_chat_blocks_raw_json(self):
        backend = self._backend({"structured-output-policy": "block"})
        response = mock.MagicMock()
        response.__enter__.return_value.read.return_value = json.dumps(
            {"choices": [{"message": {"content": '{"tool":"call"}'}}]}
        ).encode()
        with mock.patch.object(bot.urllib.request, "urlopen", return_value=response):
            with self.assertRaises(bot.UnsafeStructuredOutput):
                backend.chat("sender", "Hi")

    def test_structured_text_can_be_extracted_explicitly(self):
        self.assertEqual(
            bot.safe_model_reply('{"result":{"text":"Useful answer"}}', "extract-text"),
            "Useful answer",
        )

    def test_fenced_or_native_structured_output_cannot_bypass_policy(self):
        with self.assertRaises(bot.UnsafeStructuredOutput):
            bot.safe_model_reply('```json\n{"tool":"call"}\n```', "block")
        with self.assertRaises(bot.UnsafeStructuredOutput):
            bot.safe_model_reply({"tool": "call"}, "block")

    def test_legacy_opencode_chat_setting_migrates_to_gateway(self):
        self.assertEqual(
            bot.load_runtime_config({"backend": "opencode"})["backend"],
            "gateway",
        )


if __name__ == "__main__":
    import unittest

    unittest.main()
