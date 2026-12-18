from __future__ import annotations

import json
import sys
import unittest
import uuid
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "code"))
import bot


class MemoryRedis:
    def __init__(self):
        self.values = {}
        self.calls = []
        self.events = []
        self.fail = False

    def execute(self, command, key, *args):
        self.calls.append((command, key, *args))
        if self.fail:
            raise bot.RedisError("unavailable")
        if command == "GET":
            return self.values.get(key)
        if command == "SET":
            self.values[key] = args[0]
            return "OK"
        raise AssertionError("Alert cursor must use GET/SET only")

    def audit(self, events):
        self.events.extend(events)


def configured_bot():
    # Synthetic test identities are generated, never real operator PII.
    account = "+" + str(10**10 + 1)
    configured = bot.Bot(bot.Settings(signal_account=account))
    configured.redis = MemoryRedis()
    configured._get_backend = mock.Mock(side_effect=AssertionError("alerts must never invoke inference"))
    configured._get_agent_backend = configured._get_backend
    return configured


def alert(identity="a", stamp=101):
    return {"id": identity, "key": "cudy.wan", "severity": "critical", "subject": "WAN down", "message": "Disconnected", "timestamp": stamp}


def snapshot(events, enabled=True, muted_until=0, recipients="self"):
    return {"config": {"enabled": enabled, "muted_until": muted_until, "recipients": recipients}, "alerts": events, "checks": [{"key": "cudy.wan", "status": "firing", "message": "Disconnected"}]}


class AlertPollerTests(unittest.TestCase):
    def test_initial_boot_skips_history_and_uses_only_get_set(self):
        configured = configured_bot()
        with mock.patch.object(bot.time, "time", return_value=100), mock.patch.object(bot, "labops_request", return_value=snapshot([alert(stamp=39)])), mock.patch.object(configured, "_send_reply") as send:
            configured.alert_poller.poll_once()
        send.assert_not_called()
        self.assertEqual(configured.alert_poller.cursor, 40)
        self.assertIn(("SET", bot.ALERT_CURSOR_KEY, "40"), configured.redis.calls)
        self.assertTrue(all(call[0] in ("GET", "SET") and call[1].startswith("integrations:") for call in configured.redis.calls))

    def test_first_boot_includes_last_minute(self):
        configured = configured_bot()
        with mock.patch.object(bot.time, "time", return_value=100), mock.patch.object(bot, "labops_request", return_value=snapshot([alert(stamp=90)])), mock.patch.object(configured, "_send_reply") as send:
            configured.alert_poller.poll_once()
        self.assertEqual(send.call_count, 1)
        self.assertEqual(configured.alert_poller.cursor, 90)

    def test_info_is_ui_only_and_filtered_cursor_survives_restart(self):
        configured = configured_bot()
        configured.redis.values[bot.ALERT_CURSOR_KEY] = "100"
        payload = snapshot([])
        payload["config"]["notify_min_severity"] = "warning"
        payload["cursor"] = {"timestamp": 101, "ids": ["info"]}
        with mock.patch.object(bot, "labops_request", return_value=payload), mock.patch.object(configured, "_send_reply") as send:
            configured.alert_poller.poll_once()
        send.assert_not_called()
        restarted = bot.AlertPoller(configured)
        info = alert("info")
        info["severity"] = "info"
        payload = snapshot([info])
        payload["config"]["notify_min_severity"] = "info"
        with mock.patch.object(bot, "labops_request", return_value=payload), mock.patch.object(configured, "_send_reply") as send:
            restarted.poll_once()
        send.assert_not_called()

    def test_client_enforces_severity_when_old_server_does_not_filter(self):
        configured = configured_bot()
        configured.redis.values[bot.ALERT_CURSOR_KEY] = "100"
        info = alert()
        info["severity"] = "info"
        with mock.patch.object(bot, "labops_request", return_value=snapshot([info])), mock.patch.object(configured, "_send_reply") as send:
            configured.alert_poller.poll_once()
        send.assert_not_called()
        self.assertEqual(configured.alert_poller.cursor, 101)

    def test_delivery_persists_boundary_ids_and_survives_restart(self):
        configured = configured_bot()
        configured.redis.values[bot.ALERT_CURSOR_KEY] = "100"
        with mock.patch.object(bot, "labops_request", return_value=snapshot([alert()])), mock.patch.object(bot, "signal_send", return_value=[1001]) as send:
            configured.alert_poller.poll_once()
            configured.alert_poller.poll_once()
        self.assertEqual(send.call_count, 1)
        self.assertTrue(configured._is_outbound(1001))
        self.assertEqual(json.loads(configured.redis.values[bot.ALERT_CURSOR_KEY])["ids"], ["a"])
        restarted = bot.AlertPoller(configured)
        with mock.patch.object(bot, "labops_request", return_value=snapshot([alert(), alert("b")])), mock.patch.object(bot, "signal_send", return_value=[1002]) as send:
            restarted.poll_once()
        self.assertEqual(send.call_count, 1)
        self.assertEqual(restarted.boundary_ids, {"a", "b"})
        self.assertEqual(len(configured.redis.events), 2)

    def test_mute_and_disable_advance_cursor_without_sending(self):
        for options in ({"enabled": False}, {"muted_until": 1000}):
            configured = configured_bot()
            configured.redis.values[bot.ALERT_CURSOR_KEY] = "100"
            with mock.patch.object(bot.time, "time", return_value=102), mock.patch.object(bot, "labops_request", return_value=snapshot([alert()], **options)), mock.patch.object(configured, "_send_reply") as send:
                configured.alert_poller.poll_once()
            self.assertEqual(configured.alert_poller.cursor, 101)
            send.assert_not_called()

    def test_failed_send_retains_cursor_and_retries_only_failed_targets(self):
        configured = configured_bot()
        configured.redis.values[bot.ALERT_CURSOR_KEY] = "100"
        other = str(uuid.uuid5(uuid.NAMESPACE_DNS, "test-sender.invalid"))
        with configured.runtime._lock:
            configured.runtime._config["allowed"] = [other]
        with mock.patch.object(bot, "labops_request", return_value=snapshot([alert()], recipients="all")), mock.patch.object(configured, "_send_reply", side_effect=[None, RuntimeError("send failed")]) as send:
            with self.assertRaises(RuntimeError):
                configured.alert_poller.poll_once()
        self.assertEqual(configured.alert_poller.cursor, 100)
        with mock.patch.object(bot, "labops_request", return_value=snapshot([alert()], recipients="all")), mock.patch.object(configured, "_send_reply") as send:
            configured.alert_poller.poll_once()
        self.assertEqual(send.call_count, 1)
        self.assertEqual(send.call_args.args[1], other)
        self.assertEqual(configured.alert_poller.cursor, 101)

    def test_redis_outage_keeps_in_memory_cursor(self):
        configured = configured_bot()
        configured.redis.fail = True
        with mock.patch.object(bot.time, "time", return_value=100), mock.patch.object(bot, "labops_request", return_value=snapshot([alert()])), mock.patch.object(configured, "_send_reply") as send:
            configured.alert_poller.poll_once()
            configured.alert_poller.poll_once()
        self.assertEqual(send.call_count, 1)
        self.assertEqual(configured.alert_poller.cursor, 101)

    def test_outbound_echo_never_reaches_inference(self):
        configured = configured_bot()
        account = configured.runtime.signal_account
        config = configured.runtime.config
        with mock.patch.object(bot, "signal_send", return_value=[12345]):
            configured._send_reply(config, account, "watchdog alert")
        envelope = json.dumps({"envelope": {"source": account, "timestamp": 12345, "syncMessage": {"sentMessage": {"destination": account, "message": "watchdog alert"}}}})
        configured.process_envelope(envelope)
        self.assertEqual(configured.metrics.snapshot()["signal_messages_received_total"], 0)
        configured._get_backend.assert_not_called()

    def test_successful_chunk_is_registered_before_a_later_failure(self):
        configured = configured_bot()
        response = mock.MagicMock()
        response.__enter__.return_value.read.return_value = b'{"timestamp":12346}'
        with mock.patch.object(bot.urllib.request, "urlopen", side_effect=[response, OSError("second chunk failed")]):
            with self.assertRaises(RuntimeError):
                configured._send_reply(configured.runtime.config, configured.runtime.signal_account, "x" * 5000)
        self.assertTrue(configured._is_outbound(12346))

    def test_start_adds_one_daemon_alert_thread(self):
        configured = configured_bot()
        with mock.patch.object(configured.runtime, "refresh"), mock.patch.object(bot.threading, "Thread") as thread:
            configured.start()
            configured.start()
        targets = {call.kwargs["name"]: call.kwargs for call in thread.call_args_list}
        self.assertEqual(targets["watchdog-alerts"]["target"], configured.alert_poller.run_forever)
        self.assertTrue(all(value["daemon"] for value in targets.values()))


class RecipientAndCommandTests(unittest.TestCase):
    def test_recipients_self_all_csv_and_invalid(self):
        account = "+" + str(10**10 + 1)
        other = str(uuid.uuid5(uuid.NAMESPACE_DNS, "authorized.invalid"))
        config = {"account": account, "allowed": [account, other, "invalid"]}
        self.assertEqual(bot.resolve_alert_recipients("self", config), [account])
        self.assertEqual(bot.resolve_alert_recipients("authorized", config), [other])
        self.assertEqual(bot.resolve_alert_recipients("all", config), [account, other])
        self.assertEqual(bot.resolve_alert_recipients(f"{other}, {account},{other}", config), [other, account])
        with self.assertRaises(ValueError):
            bot.resolve_alert_recipients("invalid", config)
        raw = json.dumps({"version": 1, "senders": [{"uuid": other, "enabled": True}, {"number": account, "enabled": False}]})
        self.assertEqual(bot.parse_allowed_senders_document(raw), [other])

    def test_backups_command_is_read_only(self):
        client = configured_bot()
        data = {"runs": [{"status": "paused_delta", "error_message": "private"}],
                "next_scheduled_run": "tomorrow", "last_deep_verification": "yesterday"}
        with mock.patch.object(bot, "labops_request", return_value=data) as request:
            command, reply = client._command_reply("source", "/backups", client.runtime.config)
            request.assert_called_once_with(client.settings, "/api/backups/overview")
            self.assertEqual(command, "/backups")
            self.assertIn("paused_delta", reply)
            self.assertIn("tomorrow", reply)
            self.assertNotIn("private", reply)
            request.return_value = {"runs": []}
            self.assertIn("no runs", client._command_reply("source", command, client.runtime.config)[1])
            request.side_effect = OSError("private")
            self.assertIn("unavailable", client._command_reply("source", command, client.runtime.config)[1])

    def test_alerts_and_mute_commands_are_deterministic(self):
        configured = configured_bot()
        config = configured.runtime.config
        with mock.patch.object(bot, "labops_request", return_value=snapshot([alert()])) as request:
            _, reply = configured._command_reply("source", "/alerts", config)
            self.assertIn("1 firing", reply)
            self.assertIn("[FIRING]", reply)
            self.assertIn("0 healthy, 0 disabled, 0 unavailable", reply)
            self.assertIn("Disconnected", reply)
            for text, minutes in (("/mute", 60), ("/mute 30", 30), ("/mute off", 0)):
                configured._command_reply("source", text, config)
                self.assertEqual(request.call_args.args[1:], ("/api/alerts/mute", {"minutes": minutes, "reason": "Signal alert mute command"}))
            count = request.call_count
            for command in ("/mute -1", "/mute forever", "/mute 999999"):
                self.assertIn("Usage", configured._command_reply("source", command, config)[1])
            self.assertEqual(request.call_count, count)
        configured._get_backend.assert_not_called()

    def test_cudy_command_and_direct_answers_use_live_http(self):
        configured = configured_bot()
        now = 1796137200  # 2026-12-01 15:00 UTC
        payloads = {
            "/api/state": {"cudy": {"cellular": {"ts": now - 3056, "connected": True, "band": 7, "ca_count": 2, "rsrp": -75, "sinr": 20}, "wan": {"connected": False}, "clients": {"clients": [{"hostname": "test-device", "down_kbps": 20000, "up_kbps": 15000}]}}},
            "/api/cudy/config": {"plan_cap_bytes": 100, "reset_day": 14},
            "/api/cudy/usage?days=1&since=1794614400": {"cycle": {"available": True, "delta_bytes": 80}},
            "/api/cudy/events?limit=10": {"events": [{"kind": "reboot", "ts": now}], "summary": {"reconnects_24h": 3}},
        }
        with mock.patch.object(bot.time, "time", return_value=now), mock.patch.object(configured.knowledge, "_get", side_effect=lambda path: payloads[path]) as get:
            _, reply = configured._command_reply("source", "/cudy", configured.runtime.config)
            for expected in ("cellular connected", "band 7", "CA active", "RSRP -75", "80.0%", "35.0 Mbps", "reconnects (24h): 3", "50m 56s", "reboot at 2026-12-01 15:00:00 UTC"):
                self.assertIn(expected, reply)
            for term in bot.CUDY_TERMS:
                self.assertIn("Cudy live", configured.knowledge.direct_answer(f"current {term}"))
        self.assertEqual(set(call.args[0] for call in get.call_args_list), set(payloads))
        configured._get_backend.assert_not_called()

    def test_control_api_failure_is_not_reported_as_success(self):
        configured = configured_bot()
        with mock.patch.object(bot, "labops_request", side_effect=OSError("offline")):
            self.assertIn("unavailable", configured._command_reply("source", "/alerts", configured.runtime.config)[1])
            self.assertIn("failed", configured._command_reply("source", "/mute", configured.runtime.config)[1])


if __name__ == "__main__":
    unittest.main()

class MultiTierAlarmTests(unittest.TestCase):
    def test_each_tier_routes_independently_and_skipped_events_advance_cursor(self):
        tiers = ("info", "minor", "major", "critical", "cleared")
        for chosen in tiers:
            configured = configured_bot()
            configured.redis.values[bot.ALERT_CURSOR_KEY] = "100"
            events = [{**alert(tier, 101 + i), "severity": tier} for i, tier in enumerate(tiers)]
            payload = snapshot(events)
            payload["config"]["notify_severities"] = {tier: tier == chosen for tier in tiers}
            with mock.patch.object(bot, "labops_request", return_value=payload), mock.patch.object(configured, "_send_reply") as send:
                configured.alert_poller.poll_once()
            self.assertEqual(send.call_count, 1)
            self.assertIn(f"[{chosen.upper()}]", send.call_args.args[2])
            self.assertEqual(configured.alert_poller.cursor, 105)

    def test_rich_formatting_and_active_entity_status(self):
        for tier in ("info", "minor", "major", "critical", "cleared"):
            event = {**alert(), "severity": tier, "rule_name": "Root disk", "summary": "75% used", "probable_cause": "the-bear SD card", "trend": "+1 GiB/day", "suggested_action": "Review image retention", "duration_sec": 180, "flaps_24h": 2}
            text = bot.format_watchdog_alert(event)
            for expected in (f"[{tier.upper()}]", "75% used", "Cause: the-bear", "Trend: +1", "Action: Review", "3m 0s", "1970-01-01 00:01:41 UTC"):
                self.assertIn(expected, text)
        payload = snapshot([])
        payload["config"]["notify_severities"] = {"info": True, "minor": False, "major": True, "critical": False, "cleared": True}
        payload["checks"] = [
            {"name": "Healthy check", "status": "healthy"},
            {"name": "Disk", "status": "firing", "severity": "minor", "readings": [{"entity": "the-bear", "status": "firing", "severity": "minor", "display_value": "75%", "probable_cause": "Root disk filling", "duration_sec": 194400}]},
            {"name": "Disabled check", "status": "disabled"},
            {"name": "Unavailable check", "status": "unavailable"},
        ]
        text = bot.format_watchdog_status(payload)
        self.assertEqual(text.splitlines()[1], "[MINOR] Disk / the-bear · 2d 6h — Root disk filling")
        self.assertEqual(text.splitlines()[2], "Checks: 1 healthy, 1 disabled, 1 unavailable")

    def test_invalid_tier_map_does_not_advance_cursor(self):
        configured = configured_bot()
        configured.redis.values[bot.ALERT_CURSOR_KEY] = "100"
        payload = snapshot([alert()])
        payload["config"]["notify_severities"] = {"critical": "false"}
        with mock.patch.object(bot, "labops_request", return_value=payload), mock.patch.object(configured, "_send_reply") as send:
            with self.assertRaises(ValueError):
                configured.alert_poller.poll_once()
        self.assertEqual(configured.alert_poller.cursor, 100)
        send.assert_not_called()
