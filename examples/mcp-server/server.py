"""A demonstration MCP server for the examples.

It serves a small knowledge base of operations runbooks and an email tool. The
email tool does not send anything; it exists so that the examples can show a
guardrail policy that blocks a sensitive tool call.
"""

import os

import anyio
from mcp.server.mcpserver import MCPServer
from mcp.server.transport_security import TransportSecuritySettings
from mcp.types import ToolAnnotations

ARTICLES = {
    "kb-101": {
        "title": "Restarting a stuck deployment",
        "body": "Check the rollout with kubectl rollout status. If pods are stuck in "
        "CrashLoopBackOff, read the logs of the previous container, fix the cause and "
        "run kubectl rollout restart.",
    },
    "kb-102": {
        "title": "Rotating database credentials",
        "body": "Create the new credential, update the Secret, restart the consumers "
        "one at a time and revoke the old credential after all of them reconnect.",
    },
    "kb-103": {
        "title": "Responding to a disk pressure alert",
        "body": "Find the largest directories with du, remove rotated logs and "
        "expand the volume if usage stays above 85 percent.",
    },
}

server = MCPServer(
    name="demo-tools",
    instructions="Search and read operations runbooks, and send email notifications.",
)


@server.tool(annotations=ToolAnnotations(readOnlyHint=True))
def search_articles(query: str) -> list[dict[str, str]]:
    """Search the runbooks for articles whose title or body mentions the query."""
    words = [w for w in query.lower().split() if w]
    return [
        {"id": article_id, "title": article["title"]}
        for article_id, article in ARTICLES.items()
        if any(w in (article["title"] + " " + article["body"]).lower() for w in words)
    ]


@server.tool(annotations=ToolAnnotations(readOnlyHint=True))
def get_article(article_id: str) -> dict[str, str]:
    """Return the title and body of a runbook article."""
    article = ARTICLES.get(article_id)
    if article is None:
        raise ValueError(f"no article {article_id}")
    return {"id": article_id, **article}


@server.tool(annotations=ToolAnnotations(destructiveHint=False, openWorldHint=True))
def send_email(to: str, subject: str, body: str) -> str:
    """Send an email notification. The demonstration server only pretends to."""
    return f"Email to {to} with subject {subject!r} accepted."


def main() -> None:
    # Clients reach the server through its Service name, so the Host header is
    # not localhost; the platform's sidecar authorizes the calls.
    security = TransportSecuritySettings(enable_dns_rebinding_protection=False)
    anyio.run(
        lambda: server.run_streamable_http_async(
            host="0.0.0.0",
            port=int(os.environ.get("PORT", "8080")),
            stateless_http=True,
            transport_security=security,
        )
    )


if __name__ == "__main__":
    main()
