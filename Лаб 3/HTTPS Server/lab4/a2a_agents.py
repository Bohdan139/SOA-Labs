import argparse
import json
import os
import threading
import time
import urllib.request
import urllib.error
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any, Dict

from lab4_core import HttpApi, injection_score, validate_id, validate_path


def agent_card(name: str, description: str, url: str, skills: list) -> Dict[str, Any]:
    return {
        "name": name,
        "description": description,
        "url": url,
        "protocolVersion": "0.3.0",
        "version": "1.0.0",
        "capabilities": {"streaming": False, "pushNotifications": False, "stateTransitionHistory": True},
        "defaultInputModes": ["application/json"],
        "defaultOutputModes": ["application/json"],
        "skills": skills,
    }


class TaskStore:
    def __init__(self):
        self.tasks: Dict[str, Dict[str, Any]] = {}
        self.lock = threading.Lock()

    def create(self, task_id: str, message: Dict[str, Any]) -> Dict[str, Any]:
        task = {"id": task_id, "status": {"state": "submitted"}, "messages": [message],
                "history": [{"state": "submitted", "at": int(time.time())}]}
        with self.lock:
            self.tasks[task_id] = task
        return task

    def transition(self, task_id: str, state: str, **fields):
        with self.lock:
            task = self.tasks[task_id]
            task["status"] = {"state": state, **fields}
            task["history"].append({"state": state, "at": int(time.time())})
            return dict(task)

    def get(self, task_id: str) -> Dict[str, Any]:
        with self.lock:
            return dict(self.tasks.get(task_id, {}))


class RabbitPublisher:
    def __init__(self):
        self.url = os.getenv("RABBITMQ_URL", "")

    def publish(self, routing_key: str, payload: Dict[str, Any]) -> bool:
        if not self.url:
            return False
        try:
            import pika
            connection = pika.BlockingConnection(pika.URLParameters(self.url))
            channel = connection.channel()
            channel.exchange_declare(exchange="images", exchange_type="topic", durable=True)
            channel.basic_publish(
                exchange="images", routing_key=routing_key,
                body=json.dumps(payload).encode("utf-8"),
                properties=pika.BasicProperties(content_type="application/json", delivery_mode=2,
                                                 message_id=str(uuid.uuid4()), correlation_id=str(payload.get("taskId", ""))),
            )
            connection.close()
            return True
        except Exception:
            return False


def read_json(request) -> Dict[str, Any]:
    length = int(request.headers.get("Content-Length", "0"))
    if length > 65536:
        raise ValueError("request too large")
    return json.loads(request.rfile.read(length).decode("utf-8"))


class AgentServer(ThreadingHTTPServer):
    def __init__(self, address, role: str):
        super().__init__(address, AgentHandler)
        self.role = role
        self.tasks = TaskStore()
        self.publisher = RabbitPublisher()
        self.api = HttpApi(
            os.getenv("CATALOG_URL", "http://catalog.localhost"),
            os.getenv("STORAGE_URL", "http://storage.localhost"),
        )
        port = address[1]
        public = os.getenv("A2A_PUBLIC_URL", f"http://0.0.0.0:{port}")
        if role == "producer":
            skills = [
                {"id": "initiate-image-operation", "name": "Initiate upload operation",
                 "description": "Starts an image/catalog/saga task and tracks task state.",
                 "tags": ["storage", "saga", "producer"]},
                {"id": "get-saga-state", "name": "Track saga state",
                 "description": "Reports the status of an existing saga.",
                 "tags": ["storage", "saga", "status"]},
            ]
            self.card = agent_card("storage-a2a-producer", "A2A producer for Storage and saga operations",
                                   public, skills)
        else:
            skills = [
                {"id": "consume-image-event", "name": "Process image event",
                 "description": "Creates or reconciles a Catalog item and reports compensation needs.",
                 "tags": ["catalog", "rabbitmq", "consumer"]},
                {"id": "handle-compensation", "name": "Handle compensation",
                 "description": "Processes failed or compensated uploads.",
                 "tags": ["catalog", "compensation", "saga"]},
            ]
            self.card = agent_card("catalog-a2a-consumer", "A2A consumer for Catalog image events",
                                   public, skills)


class AgentHandler(BaseHTTPRequestHandler):
    server: "AgentServer"

    def send_json(self, status: int, payload: Dict[str, Any]):
        body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path in ("/.well-known/agent.json", "/.well-known/agent-card.json"):
            self.send_json(200, self.server.card)
        elif self.path == "/healthz":
            self.send_json(200, {"status": "ok"})
        elif self.path.startswith("/tasks/"):
            task_id = validate_id(self.path.rsplit("/", 1)[-1])
            task = self.server.tasks.get(task_id)
            if not task:
                self.send_json(404, {"error": "task not found"})
            else:
                self.send_json(200, task)
        else:
            self.send_json(404, {"error": "not found"})

    def do_POST(self):
        if self.path not in ("/tasks", "/tasks/send"):
            self.send_json(404, {"error": "not found"})
            return
        try:
            body = read_json(self)
            message = body.get("message") or body
            text = message.get("text") or message.get("content") or ""
            if not isinstance(text, str) or len(text) > 4000 or injection_score(text):
                raise ValueError("invalid or unsafe task message")
            task_id = str(body.get("id") or uuid.uuid4())
            task = self.server.tasks.create(task_id, {"role": "user", "content": text})
            if self.server.role == "producer":
                consumer_url = os.getenv("A2A_CONSUMER_URL", "http://a2a-consumer:8080")
                request = urllib.request.Request(
                    consumer_url + "/tasks/send",
                    data=json.dumps({"id": task_id, "message": {"text": text}}).encode("utf-8"),
                    headers={"Content-Type": "application/json"},
                    method="POST",
                )
                try:
                    with urllib.request.urlopen(request, timeout=15) as response:
                        forwarded = json.loads(response.read().decode("utf-8"))
                    self.server.tasks.transition(task_id, "working")
                    self.server.publisher.publish("a2a.task.forwarded", {
                        "taskId": task_id, "skill": "initiate-image-operation",
                    })
                except urllib.error.URLError as exc:
                    forwarded = {"error": str(exc)}
                    self.server.tasks.transition(task_id, "failed", message="consumer unavailable")
                task = self.server.tasks.get(task_id)
                task["forwarded"] = forwarded
                self.send_json(202, task)
            else:
                # Consumer lifecycle is synchronous for a predictable testable integration.
                self.server.tasks.transition(task_id, "working")
                self.server.publisher.publish("a2a.task.received", {"taskId": task_id, "text": text})
                try:
                    parts = json.loads(text) if text.strip().startswith("{") else {}
                    if parts:
                        user_id = validate_id(parts.get("user_id", ""))
                        saga_id = validate_id(parts["saga_id"]) if parts.get("saga_id") else ""
                        token = parts.get("token", "")
                        result = self.server.api.request(
                            self.server.api.catalog_url, "GET",
                            "/" + user_id + ("/" + validate_path(parts["path"]) if parts.get("path") else ""),
                            token,
                        )
                        if saga_id:
                            saga = self.server.api.request(
                                self.server.api.storage_url, "GET", "/sagas/" + saga_id, token)
                            result["saga"] = saga
                    else:
                        result = {"accepted": True, "summary": "event message processed"}
                    self.server.tasks.transition(task_id, "completed", artifacts=[{"name": "result", "parts": [result]}])
                    self.server.publisher.publish("a2a.task.completed", {
                        "taskId": task_id, "skill": "consume-image-event",
                    })
                except Exception as exc:
                    self.server.tasks.transition(task_id, "failed", message=str(exc)[:500])
                self.send_json(202, self.server.tasks.get(task_id))
        except Exception as exc:
            self.send_json(400, {"error": str(exc)[:500]})

    def log_message(self, format, *args):
        return


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--role", choices=["producer", "consumer"], required=True)
    args = parser.parse_args()
    port = int(os.getenv("A2A_PORT", "8080"))
    host = os.getenv("A2A_HOST", "0.0.0.0")
    AgentServer((host, port), args.role).serve_forever()


if __name__ == "__main__":
    main()
