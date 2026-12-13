from __future__ import annotations

import sys
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "code"))
import bot


def summary():
    return {
        "cudy": {"connected": True, "band": 7, "ca_active": True, "signal": {"rsrp": -75, "sinr": 20}, "quota": {"used_gib": 13.5, "cap_gib": 300, "used_pct": 4.5}, "clients": [
            {"mac": "02:00:00:00:00:01", "ip": "192.0.2.1", "hostname": "test-host", "friendly_name": "Test laptop", "trusted": True, "connection_label": "Wired LAN", "mbps": 2.5},
            {"mac": "02:00:00:00:00:02", "ip": "192.0.2.2", "hostname": "new-host", "friendly_name": "new-host", "trusted": False, "connection_label": "Stonet Wi-Fi", "randomized_mac": True, "mbps": 0.5},
        ]},
        "sensors": {"temp_c": 25.1, "humidity_pct": 45, "light_raw": 199, "light_classification": "dim", "age_sec": {"sensor_temp_c": 3056, "sensor_humidity_pct": 3, "sensor_analog": 1}},
        "nodes": [{"name": node, "cpu_pct": 6.1, "load1": 0.75, "ram": {"used_gib": 2.4, "total_gib": 3.95, "used_pct": 61.7}, "disk": {"used_gib": 21.2, "total_gib": 28.1, "used_pct": 75.7}} for node in ("the-bear", "vaio-server")],
        "watchdog": {"counts": {"critical": 0, "major": 0, "minor": 1, "info": 0, "unavailable": 0}, "active_alarms": [{"severity": "minor", "summary": "the-bear disk 75.7%", "duration_sec": 180}]},
    }


class StatusSummaryTests(unittest.TestCase):
    def setUp(self):
        self.configured = bot.Bot(bot.Settings())
        self.config = self.configured.runtime.config
        self.configured._get_backend = mock.Mock(side_effect=AssertionError("status must not invoke inference"))
        self.configured._get_agent_backend = self.configured._get_backend

    def test_commands_and_aliases_use_exactly_one_summary_get(self):
        expected = {
            "/status": ("Cudy LTE: connected", "4.5%", "Room sensors", "the-bear", "vaio-server", "1 trusted, 1 unknown", "[MINOR]", "3m 0s"),
            "/sensors": ("25.1 °C", "45.0%", "199 raw", "dim", "DHT11 temperature 50m 56s", "LDR 1s"),
            "/nodes": ("the-bear", "vaio-server", "CPU 6.1%", "load1 0.75", "RAM 2.4/4.0 GiB", "Disk / 21.2/28.1 GiB (75.7%)"),
            "/devices": ("[TRUSTED] [Wired LAN] Test laptop", "[UNKNOWN] [Stonet Wi-Fi] [Randomized MAC] new-host", "192.0.2.1", "02:00:00:00:00:02", "2.50 Mbps", "500 kbps"),
        }
        aliases = {"/lab": "/status", "/env": "/sensors", "/clients": "/devices"}
        for command in [*expected, *aliases]:
            with self.subTest(command=command), mock.patch.object(bot, "labops_request", return_value=summary()) as request:
                name, reply = self.configured._command_reply("test-sender", command, self.config)
                self.assertEqual(name, command)
                request.assert_called_once_with(self.configured.settings, "/api/status/summary")
                for text in expected[aliases.get(command, command)]:
                    self.assertIn(text, reply)
        self.configured._get_backend.assert_not_called()

    def test_cassetto_summary_only_when_connected(self):
        snapshot = summary()
        vault = {"cloud_connected": False, "queued": 4, "policy": {"sync_enabled": True}, "last_sync_status": "ok"}
        snapshot["cassetto"] = vault
        self.assertNotIn("Cassetto", bot.format_lab_status(snapshot))
        vault["cloud_connected"] = True
        self.assertIn("Cassetto: 4 queued · sync enabled · last ok", bot.format_lab_status(snapshot))

    def test_missing_readings_are_unavailable_not_zero(self):
        data = {"cudy": {"connected": None, "clients_error": "stale"}, "sensors": {"temp_c": None}, "nodes": [{"name": "the-bear", "cpu_pct": None, "ram": {}, "disk": {}}]}
        for formatter in (bot.format_lab_status, bot.format_sensor_status, bot.format_node_status, bot.format_device_status):
            text = formatter(data)
            self.assertIn("unavailable", text)
            self.assertNotIn("0.0%", text)

    def test_http_failure_is_explicit_and_never_calls_inference(self):
        with mock.patch.object(bot, "labops_request", side_effect=OSError("offline")):
            for command in ("/status", "/sensors", "/nodes", "/devices"):
                self.assertIn("currently unavailable", self.configured._command_reply("sender", command, self.config)[1])
        self.configured._get_backend.assert_not_called()

    def test_device_output_is_bounded_and_names_cannot_inject_lines(self):
        data = summary()
        data["cudy"]["clients"][0]["friendly_name"] = "Test\nInjected"
        data["cudy"]["clients"] *= 20
        text = bot.format_device_status(data)
        self.assertIn("Test Injected", text)
        self.assertIn("Showing 30 of 40", text)

    def test_idle_cudy_wifi_client(self):
        data = summary()
        data["cudy"]["clients"][0].update(connection_label="Cudy Wi-Fi", mbps=0)
        text = bot.format_device_status(data)
        self.assertIn("[Cudy Wi-Fi]", text)
        self.assertIn(" · Idle", text)

    def test_help_lists_all_operational_commands(self):
        text = self.configured._command_reply("sender", "/help", self.config)[1]
        for command in ("/status", "/sensors", "/nodes", "/devices", "/cudy", "/alerts", "/mute"):
            self.assertIn(command, text)
