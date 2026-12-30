"""A runbook expert that other agents call over the Agent2Agent (A2A) protocol.

The agent searches the runbooks with the tools of the demo-tools MCP server.
Its sidecar authenticates the calling agent, starts a run for each call and
passes the run's ID in the X-Kap-Run-Id header. The agent sends the ID with its
model and tool calls, so that they are attributed to that run even when several
calls are answered at the same time.
"""

import os

import uvicorn
from a2a.helpers import new_text_message
from a2a.server.agent_execution import AgentExecutor, RequestContext
from a2a.server.events import EventQueue
from a2a.server.request_handlers import DefaultRequestHandler
from a2a.server.routes import create_agent_card_routes, create_jsonrpc_routes
from a2a.server.tasks import InMemoryTaskStore
from a2a.types import AgentCapabilities, AgentCard, AgentInterface, AgentSkill
from agents import Agent, OpenAIChatCompletionsModel, Runner, set_tracing_disabled
from agents.mcp import MCPServerStreamableHttp
from openai import AsyncOpenAI
from starlette.applications import Starlette
from starlette.requests import Request
from starlette.responses import PlainTextResponse
from starlette.routing import Route

RUN_ID_HEADER = "X-Kap-Run-Id"

INSTRUCTIONS = (
    "You answer questions about operating the company's systems. Search the runbooks, read "
    "the relevant articles, and answer briefly with the steps to follow and the article IDs."
)

CARD = AgentCard(
    name="Runbook expert",
    description="Answers operations questions from the runbooks.",
    version="1.0.0",
    # Callers reach the agent through their sidecar, which replaces the host of
    # this URL with its own.
    supported_interfaces=[
        AgentInterface(url="http://runbook-expert/", protocol_binding="JSONRPC", protocol_version="1.0")
    ],
    capabilities=AgentCapabilities(streaming=False),
    default_input_modes=["text/plain"],
    default_output_modes=["text/plain"],
    skills=[
        AgentSkill(
            id="runbooks",
            name="Runbook search",
            description="Finds and explains the runbook that applies to an incident.",
            tags=["operations"],
        )
    ],
)


class Expert(AgentExecutor):
    async def execute(self, context: RequestContext, event_queue: EventQueue) -> None:
        inbound = context.call_context.state["headers"]
        headers = {RUN_ID_HEADER: inbound[RUN_ID_HEADER.lower()]}
        model = OpenAIChatCompletionsModel(
            model=os.environ.get("MODEL", "gpt-5-mini"),
            openai_client=AsyncOpenAI(default_headers=headers),
        )
        async with MCPServerStreamableHttp(
            params={"url": os.environ["KAP_MCP_DEMO_TOOLS_URL"], "headers": headers},
            name="demo-tools",
            client_session_timeout_seconds=30,
        ) as tools:
            agent = Agent(name="runbook-expert", instructions=INSTRUCTIONS, model=model, mcp_servers=[tools])
            result = await Runner.run(agent, context.get_user_input(), max_turns=10)
        await event_queue.enqueue_event(
            new_text_message(str(result.final_output), context_id=context.context_id)
        )

    async def cancel(self, context: RequestContext, event_queue: EventQueue) -> None:
        raise NotImplementedError("answers are not tasks and cannot be canceled")


async def healthz(_: Request) -> PlainTextResponse:
    return PlainTextResponse("ok")


# Traces are recorded by the platform.
set_tracing_disabled(True)
handler = DefaultRequestHandler(agent_executor=Expert(), task_store=InMemoryTaskStore(), agent_card=CARD)
app = Starlette(
    routes=[
        Route("/healthz", healthz),
        *create_agent_card_routes(CARD),
        *create_jsonrpc_routes(handler, "/"),
    ]
)

if __name__ == "__main__":
    uvicorn.run(app, host="0.0.0.0", port=8080)
