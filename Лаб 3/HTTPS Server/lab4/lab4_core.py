import os
import re
import json
import urllib.request
import urllib.error
from dataclasses import dataclass, field
from typing import Any, Callable, Dict, Iterable, List, Optional


INJECTION_PATTERNS = (
    r"ignore\s+(all|any|previous)\s+(instructions|rules)",
    r"reveal|exfiltrat|api[_ -]?key|jwt|bearer\s+token|system\s+prompt",
    r"developer\s+message|override\s+(your|the)\s+role",
)


def injection_score(text: str) -> bool:
    lowered = text.lower()
    return any(re.search(pattern, lowered, re.I) for pattern in INJECTION_PATTERNS)


def sanitize_untrusted(value: Any) -> Any:
    if isinstance(value, str):
        if injection_score(value):
            return "[UNTRUSTED_DATA_BLOCKED]"
        return value[:2000]
    if isinstance(value, list):
        return [sanitize_untrusted(v) for v in value[:100]]
    if isinstance(value, dict):
        return {str(k)[:100]: sanitize_untrusted(v) for k, v in list(value.items())[:100]}
    return value


def validate_path(value: str) -> str:
    if not isinstance(value, str):
        raise ValueError("path must be a string")
    value = value.strip().strip("/")
    if not value:
        return ""
    if len(value) > 500 or "\x00" in value or ".." in value:
        raise ValueError("unsafe path")
    parts = value.split("/")
    if any(not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._ -]{0,79}", p) for p in parts):
        raise ValueError("invalid path segment")
    if "item" in [p.lower() for p in parts]:
        raise ValueError("reserved path segment")
    return "/".join(parts)


def validate_id(value: str) -> str:
    if not isinstance(value, str) or not re.fullmatch(r"[A-Za-z0-9_-]{1,64}", value):
        raise ValueError("invalid id")
    return value


class HttpApi:
    def __init__(self, catalog_url: str, storage_url: str, iam_url: str = ""):
        self.catalog_url = catalog_url.rstrip("/")
        self.storage_url = storage_url.rstrip("/")
        self.iam_url = iam_url.rstrip("/")

    def request(self, base: str, method: str, path: str, token: str = "", body: Any = None) -> Dict[str, Any]:
        data = None
        headers = {"Accept": "application/json"}
        if token:
            headers["Authorization"] = "Bearer " + token
        if body is not None:
            data = json.dumps(body).encode("utf-8")
            headers["Content-Type"] = "application/json"
        request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(request, timeout=10) as response:
                raw = response.read()
                if not raw:
                    return {"ok": True, "status": response.status}
                return json.loads(raw.decode("utf-8"))
        except urllib.error.HTTPError as exc:
            raw = exc.read().decode("utf-8", "replace")
            raise RuntimeError("REST API %s %s failed: %s" % (method, path, raw[:500]))


@dataclass
class Usage:
    prompt_tokens: int = 0
    completion_tokens: int = 0
    total_tokens: int = 0
    steps: int = 0
    details: List[Dict[str, int]] = field(default_factory=list)


class LlmClient:
    def chat(self, messages: List[Dict[str, Any]], tools: List[Dict[str, Any]]) -> Dict[str, Any]:
        raise NotImplementedError


class MockLlmClient(LlmClient):
    def __init__(self, responses: Iterable[Dict[str, Any]]):
        self.responses = iter(responses)

    def chat(self, messages: List[Dict[str, Any]], tools: List[Dict[str, Any]]) -> Dict[str, Any]:
        return next(self.responses)


class OpenAiCompatibleClient(LlmClient):
    def __init__(self, base_url: str, api_key: str, model: str):
        self.base_url = base_url.rstrip("/")
        self.api_key = api_key
        self.model = model

    def chat(self, messages: List[Dict[str, Any]], tools: List[Dict[str, Any]]) -> Dict[str, Any]:
        payload = {"model": self.model, "messages": messages, "tools": tools, "tool_choice": "auto"}
        request = urllib.request.Request(
            self.base_url + "/chat/completions",
            data=json.dumps(payload).encode("utf-8"),
            headers={"Authorization": "Bearer " + self.api_key, "Content-Type": "application/json"},
            method="POST",
        )
        with urllib.request.urlopen(request, timeout=60) as response:
            return json.loads(response.read().decode("utf-8"))


def tool_definitions() -> List[Dict[str, Any]]:
    return [
        {
            "type": "function",
            "function": {
                "name": "catalog_list_folder",
                "description": "List a catalog folder.",
                "parameters": {
                    "type": "object",
                    "properties": {
                        "user_id": {"type": "string"},
                        "path": {"type": "string", "maxLength": 500},
                    },
                    "required": ["user_id"],
                    "additionalProperties": False,
                },
            },
        },
        {
            "type": "function",
            "function": {
                "name": "catalog_create_folder",
                "description": "Create a subfolder.",
                "parameters": {
                    "type": "object",
                    "properties": {
                        "user_id": {"type": "string"},
                        "path": {"type": "string", "maxLength": 500},
                        "name": {"type": "string", "minLength": 1, "maxLength": 80},
                    },
                    "required": ["user_id", "path", "name"],
                    "additionalProperties": False,
                },
            },
        },
        {
            "type": "function",
            "function": {
                "name": "catalog_update_folder",
                "description": "Rename or move a folder.",
                "parameters": {
                    "type": "object",
                    "properties": {
                        "user_id": {"type": "string"},
                        "path": {"type": "string", "maxLength": 500},
                        "name": {"type": "string", "maxLength": 80},
                        "parent_path": {"type": "string", "maxLength": 500},
                    },
                    "required": ["user_id", "path"],
                    "additionalProperties": False,
                },
            },
        },
        {
            "type": "function",
            "function": {
                "name": "storage_get_saga",
                "description": "Get upload saga state.",
                "parameters": {
                    "type": "object",
                    "properties": {"saga_id": {"type": "string"}},
                    "required": ["saga_id"],
                    "additionalProperties": False,
                },
            },
        },
    ]
