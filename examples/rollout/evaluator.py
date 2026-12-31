"""Scores the runs of an agent by whether it read the runbooks before answering.

The evaluator reads the recorded steps of each run that ended and has no score
yet, and records the score "grounded": 1 if a call of a knowledge base tool
succeeded, and 0 otherwise. It needs no access to prompts or answers, and only the
Python standard library.
"""

import json
import os
import ssl
import urllib.request

API = "https://kubernetes.default.svc/apis/records.kap.dev/v1alpha1"
CREDENTIALS = "/var/run/secrets/kubernetes.io/serviceaccount"
SCORE = "grounded"
KNOWLEDGE_TOOLS = {"search_articles", "get_article"}

with open(f"{CREDENTIALS}/token") as f:
    token = f.read()
with open(f"{CREDENTIALS}/namespace") as f:
    namespace = f.read()
tls = ssl.create_default_context(cafile=f"{CREDENTIALS}/ca.crt")


def call(path: str, body: dict | None = None) -> dict:
    request = urllib.request.Request(
        f"{API}/namespaces/{namespace}/{path}",
        data=json.dumps(body).encode() if body else None,
        headers={"Authorization": f"Bearer {token}", "Content-Type": "application/json"},
    )
    with urllib.request.urlopen(request, context=tls, timeout=30) as response:
        return json.load(response)


def grounded(run: dict) -> bool:
    return any(
        step["kind"] == "ToolCall"
        and step.get("tool") in KNOWLEDGE_TOOLS
        and step["decision"]["allowed"]
        and not step.get("error")
        and not step.get("toolResultError")
        for step in run.get("steps", [])
    )


def main() -> None:
    agent = os.environ["AGENT"]
    for run in call(f"agents/{agent}/runs?since=1h&limit=200")["items"]:
        if not run.get("endedAt") or any(s["name"] == SCORE for s in run.get("scores", [])):
            continue
        name = run["metadata"]["name"]
        value = 1 if grounded(call(f"agents/{agent}/runs/{name}")) else 0
        comment = "read the runbooks" if value else "answered without the runbooks"
        call(f"runs/{name}/scores", {"name": SCORE, "value": value, "comment": comment})
        print(f"{run.get('revision', '-')} {name} {SCORE}={value}")


if __name__ == "__main__":
    main()
