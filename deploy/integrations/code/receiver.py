#!/usr/bin/env python3
"""Receive Trello webhooks and retain them in a bounded Redis Stream.

The service intentionally uses only Python's standard library. This keeps the
runtime image small and avoids downloading packages when a pod starts.
"""

from __future__ import annotations

import base64
import hashlib
import hmac
import json
import logging
import os
import socket
import time
from dataclasses import dataclass
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any
from urllib.parse import parse_qs, quote, unquote, urlparse


MAX_BODY_BYTES = 1024 * 1024
DEDUPLICATION_TTL_SECONDS = 7 * 24 * 60 * 60

# Redis executes this as one transaction. Marking an action as seen only after
# XADD succeeds ensures a temporary Redis failure cannot cause event loss.
APPEND_ONCE_LUA = """
if redis.call('EXISTS', KEYS[1]) == 1 then
  return {false, 1}
end
local id = redis.call('XADD', KEYS[2], 'MAXLEN', '~', ARGV[1], '*', unpack(ARGV, 3))
redis.call('SET', KEYS[1], '1', 'EX', ARGV[2])
return {id, 0}
"""

logging.basicConfig(
    level=os.environ.get("LOG_LEVEL", "INFO"),
    format="%(asctime)s %(levelname)s %(message)s",
)
LOG = logging.getLogger("integrations-receiver")


@dataclass(frozen=True)
class Settings:
    """Validated process configuration loaded from environment variables."""

    port: int = 8080
    redis_host: str = "redis.database.svc.cluster.local"
    redis_port: int = 6379
    redis_username: str = ""
    redis_password: str = ""
    redis_stream: str = "integrations:events"
    redis_stream_maxlen: int = 10_000
    webhook_token: str = ""
    trello_app_secret: str = ""
    trello_callback_url: str = ""
    require_trello_signature: bool = False

    @classmethod
    def from_environment(cls) -> "Settings":
        token = os.environ.get("WEBHOOK_TOKEN", "")
        origin = os.environ.get("TRELLO_CALLBACK_ORIGIN")
        callback_url = os.environ.get("TRELLO_CALLBACK_URL", "") if origin is None else ""
        if origin:
            parsed = urlparse(origin)
            if (
                parsed.scheme != "https"
                or not parsed.hostname
                or parsed.username is not None
                or parsed.path not in ("", "/")
                or parsed.params
                or parsed.query
                or parsed.fragment
            ):
                raise ValueError("TRELLO_CALLBACK_ORIGIN must be a public HTTPS origin")
            callback_url = f"https://{parsed.netloc}/trello/webhook/{quote(token, safe='')}"
        return cls(
            port=int(os.environ.get("PORT", "8080")),
            redis_host=os.environ.get("REDIS_HOST", cls.redis_host),
            redis_port=int(os.environ.get("REDIS_PORT", "6379")),
            redis_username=os.environ.get("REDIS_USERNAME", ""),
            redis_password=os.environ.get("REDIS_PASSWORD", ""),
            redis_stream=os.environ.get("REDIS_STREAM", cls.redis_stream),
            redis_stream_maxlen=int(os.environ.get("REDIS_STREAM_MAXLEN", "10000")),
            webhook_token=token,
            trello_app_secret=os.environ.get("TRELLO_APP_SECRET", ""),
            trello_callback_url=callback_url,
            require_trello_signature=origin is not None,
        )

    def validate(self) -> None:
        if not self.webhook_token:
            raise ValueError("WEBHOOK_TOKEN must be configured")
        if self.port not in range(1, 65536):
            raise ValueError("PORT must be between 1 and 65535")
        if self.redis_stream_maxlen < 1:
            raise ValueError("REDIS_STREAM_MAXLEN must be positive")
        if self.require_trello_signature and not self.trello_callback_url:
            return
        # Trello signs the body concatenated with the exact registered URL.
        if bool(self.trello_app_secret) != bool(self.trello_callback_url):
            raise ValueError(
                "TRELLO_APP_SECRET and TRELLO_CALLBACK_URL must be configured together"
            )


class RedisError(RuntimeError):
    """Raised when Redis returns an error response or closes unexpectedly."""


def encode_redis_command(*parts: object) -> bytes:
    """Encode one command using Redis' RESP2 wire format."""

    encoded = [part if isinstance(part, bytes) else str(part).encode() for part in parts]
    command = [f"*{len(encoded)}\r\n".encode()]
    for part in encoded:
        command.extend((f"${len(part)}\r\n".encode(), part, b"\r\n"))
    return b"".join(command)


def read_redis_response(stream) -> Any:
    """Decode the subset of RESP2 response types used by this service."""

    line = stream.readline()
    if not line:
        raise RedisError("Redis closed the connection")
    if not line.endswith(b"\r\n"):
        raise RedisError("Malformed Redis response")

    response_type, payload = line[:1], line[1:-2]
    if response_type == b"+":
        return payload.decode(errors="replace")
    if response_type == b"-":
        raise RedisError(payload.decode(errors="replace"))
    if response_type == b":":
        return int(payload)
    if response_type == b"$":
        size = int(payload)
        if size == -1:
            return None
        value = stream.read(size)
        terminator = stream.read(2)
        if len(value) != size or terminator != b"\r\n":
            raise RedisError("Truncated Redis bulk response")
        return value.decode(errors="replace")
    if response_type == b"*":
        size = int(payload)
        if size == -1:
            return None
        return [read_redis_response(stream) for _ in range(size)]
    raise RedisError(f"Unknown Redis response type: {response_type!r}")


class RedisClient:
    """Small one-command Redis client with an isolated connection per request."""

    def __init__(self, settings: Settings):
        self.settings = settings

    def execute(self, *parts: object, timeout: float = 5.0) -> Any:
        with socket.create_connection(
            (self.settings.redis_host, self.settings.redis_port), timeout=timeout
        ) as connection:
            connection.settimeout(timeout)
            stream = connection.makefile("rb")
            self._authenticate(connection, stream)
            connection.sendall(encode_redis_command(*parts))
            return read_redis_response(stream)

    def _authenticate(self, connection: socket.socket, stream) -> None:
        if not self.settings.redis_password:
            return
        auth = (
            ("AUTH", self.settings.redis_username, self.settings.redis_password)
            if self.settings.redis_username
            else ("AUTH", self.settings.redis_password)
        )
        connection.sendall(encode_redis_command(*auth))
        read_redis_response(stream)


def webhook_path_is_valid(path: str, settings: Settings) -> bool:
    """Use an unguessable path so unsigned HEAD probes can be authenticated."""

    if settings.require_trello_signature and not settings.trello_callback_url:
        return False
    expected = f"/trello/webhook/{settings.webhook_token}"
    return bool(settings.webhook_token) and hmac.compare_digest(unquote(path), expected)


def signature_is_valid(body: bytes, signature: str | None, settings: Settings) -> bool:
    """Validate Trello's X-Trello-Webhook HMAC when it is configured."""

    if not settings.trello_app_secret or not settings.trello_callback_url:
        return not settings.require_trello_signature
    expected = base64.b64encode(
        hmac.new(
            settings.trello_app_secret.encode(),
            body + settings.trello_callback_url.encode(),
            hashlib.sha1,
        ).digest()
    ).decode()
    return bool(signature) and hmac.compare_digest(signature, expected)


class TrelloEventStore:
    """Translate Trello payloads to bounded, retry-safe Redis Stream entries."""

    def __init__(self, redis: RedisClient, settings: Settings):
        self.redis = redis
        self.settings = settings

    def append(self, payload: dict) -> tuple[str | None, bool]:
        action = payload.get("action") if isinstance(payload.get("action"), dict) else {}
        model = payload.get("model") if isinstance(payload.get("model"), dict) else {}
        action_id = str(action.get("id", ""))
        fields = self._stream_fields(payload, action, model)

        # Payloads without an action ID cannot be deduplicated reliably.
        if not action_id:
            event_id = self.redis.execute(
                "XADD",
                self.settings.redis_stream,
                "MAXLEN",
                "~",
                self.settings.redis_stream_maxlen,
                "*",
                *fields,
            )
            return str(event_id), False

        result = self.redis.execute(
            "EVAL",
            APPEND_ONCE_LUA,
            2,
            f"integrations:dedupe:trello:{action_id}",
            self.settings.redis_stream,
            self.settings.redis_stream_maxlen,
            DEDUPLICATION_TTL_SECONDS,
            *fields,
        )
        event_id, duplicate = result
        return (str(event_id) if event_id else None), bool(duplicate)

    def list(self, after: str = "-", count: int = 100) -> list[dict]:
        start = f"({after}" if after not in ("", "-") else "-"
        response = self.redis.execute(
            "XRANGE", self.settings.redis_stream, start, "+", "COUNT", count
        )
        return decode_stream_entries(response)

    @staticmethod
    def _stream_fields(payload: dict, action: dict, model: dict) -> tuple[object, ...]:
        return (
            "source",
            "trello",
            "received_at",
            int(time.time()),
            "event_type",
            action.get("type", "unknown"),
            "action_id",
            action.get("id", ""),
            "model_id",
            model.get("id", ""),
            "payload",
            json.dumps(payload, separators=(",", ":"), ensure_ascii=False),
        )


def decode_stream_entries(response: Any) -> list[dict]:
    """Convert Redis' alternating field/value arrays to JSON-ready objects."""

    events = []
    for event_id, flat_fields in response or []:
        fields = dict(zip(flat_fields[::2], flat_fields[1::2]))
        if "payload" in fields:
            try:
                fields["payload"] = json.loads(fields["payload"])
            except json.JSONDecodeError:
                pass
        events.append({"id": event_id, **fields})
    return events


SETTINGS = Settings.from_environment()
REDIS = RedisClient(SETTINGS)
EVENTS = TrelloEventStore(REDIS, SETTINGS)


class Handler(BaseHTTPRequestHandler):
    """HTTP boundary for health checks, Trello delivery, and internal polling."""

    server_version = "integrations-receiver/1.0"
    settings = SETTINGS
    redis = REDIS
    events = EVENTS

    def log_message(self, _fmt: str, *args) -> None:
        """Write a compact access log without leaking the path token."""

        path = urlparse(self.path).path
        if path.startswith("/trello/webhook/"):
            path = "/trello/webhook/<redacted>"
        status = args[1] if len(args) > 1 else "-"
        LOG.info("%s %s %s %s", self.address_string(), self.command, path, status)

    def send_json(self, status: int, payload: dict | list) -> None:
        encoded = json.dumps(payload, separators=(",", ":"), ensure_ascii=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        if self.command != "HEAD":
            try:
                self.wfile.write(encoded)
            except (BrokenPipeError, ConnectionResetError):
                # A client can disappear after the response is committed; this
                # is not a server failure and should not emit a traceback.
                LOG.info("Client disconnected before reading the response")

    def do_HEAD(self) -> None:
        path = urlparse(self.path).path
        if webhook_path_is_valid(path, self.settings):
            self.send_json(HTTPStatus.OK, {"ok": True})
        else:
            self.send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})

    def do_GET(self) -> None:
        request = urlparse(self.path)
        if request.path == "/livez":
            self.send_json(HTTPStatus.OK, {"ok": True})
        elif request.path == "/healthz":
            self._handle_health()
        elif request.path == "/events":
            self._handle_event_list(parse_qs(request.query))
        else:
            self.send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})

    def do_POST(self) -> None:
        path = urlparse(self.path).path
        if not webhook_path_is_valid(path, self.settings):
            self.send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})
            return

        body = self._read_body()
        if body is None:
            return
        if not signature_is_valid(body, self.headers.get("X-Trello-Webhook"), self.settings):
            self.send_json(HTTPStatus.UNAUTHORIZED, {"error": "invalid signature"})
            return

        try:
            payload = json.loads(body)
            if not isinstance(payload, dict):
                raise ValueError("payload must be an object")
            event_id, duplicate = self.events.append(payload)
            self.send_json(HTTPStatus.OK, {"ok": True, "id": event_id, "duplicate": duplicate})
        except (json.JSONDecodeError, ValueError):
            self.send_json(HTTPStatus.BAD_REQUEST, {"error": "invalid JSON payload"})
        except (RedisError, OSError) as exc:
            LOG.error("Failed to persist Trello event: %s", exc)
            self.send_json(HTTPStatus.SERVICE_UNAVAILABLE, {"error": "event store unavailable"})

    def _read_body(self) -> bytes | None:
        try:
            length = int(self.headers.get("Content-Length", "0"))
        except ValueError:
            length = -1
        if length < 0 or length > MAX_BODY_BYTES:
            self.send_json(HTTPStatus.REQUEST_ENTITY_TOO_LARGE, {"error": "invalid body size"})
            return None
        return self.rfile.read(length)

    def _handle_health(self) -> None:
        try:
            pong = self.redis.execute("PING")
            self.send_json(HTTPStatus.OK, {"ok": pong == "PONG", "redis": pong})
        except (RedisError, OSError) as exc:
            LOG.warning("Redis health check failed: %s", exc)
            self.send_json(HTTPStatus.SERVICE_UNAVAILABLE, {"ok": False, "redis": "unavailable"})

    def _handle_event_list(self, params: dict[str, list[str]]) -> None:
        try:
            count = max(1, min(int(params.get("count", ["100"])[0]), 1000))
            after = params.get("after", ["-"])[0]
            self.send_json(HTTPStatus.OK, {"events": self.events.list(after, count)})
        except (ValueError, RedisError, OSError) as exc:
            LOG.warning("Event read failed: %s", exc)
            self.send_json(HTTPStatus.BAD_GATEWAY, {"error": "event store unavailable"})


def main() -> None:
    SETTINGS.validate()
    LOG.info("Listening on :%d; Redis stream=%s", SETTINGS.port, SETTINGS.redis_stream)
    ThreadingHTTPServer(("0.0.0.0", SETTINGS.port), Handler).serve_forever()


if __name__ == "__main__":
    main()
