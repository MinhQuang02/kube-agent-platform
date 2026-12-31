"""An HR assistant that acts for the employee who asks.

Its sidecar verifies the token of each request, removes it, and passes the
employee in the X-Kap-User header and the run in the X-Kap-Run-Id header. The
agent sends the run ID with its model and tool calls. From it, the sidecar knows
for whom a tool is called, and adds a token of that employee which only the tool
server accepts. The agent itself never holds a token.

POST /chat with {"message": "..."} and the employee's token as bearer token.
"""

import os

import uvicorn
from agents import Agent, OpenAIChatCompletionsModel, Runner, set_tracing_disabled
from agents.mcp import MCPServerStreamableHttp
from openai import AsyncOpenAI
from starlette.applications import Starlette
from starlette.requests import Request
from starlette.responses import JSONResponse, PlainTextResponse
from starlette.routing import Route

RUN_ID_HEADER = "X-Kap-Run-Id"

INSTRUCTIONS = (
    "You are an HR assistant. Answer questions about time off, request time off and approve "
    "requests with your tools, which act for the employee you talk to. Answer in one or two "
    "sentences. If a tool call is denied, say why."
)


async def chat(request: Request) -> JSONResponse:
    message = (await request.json())["message"]
    headers = {RUN_ID_HEADER: request.headers[RUN_ID_HEADER]}
    model = OpenAIChatCompletionsModel(
        model=os.environ.get("MODEL", "gpt-5-mini"),
        openai_client=AsyncOpenAI(default_headers=headers),
    )
    # A connection for each request, so that no call of one employee is made
    # through the session of another.
    async with MCPServerStreamableHttp(
        params={"url": os.environ["KAP_MCP_TIME_OFF_URL"], "headers": headers},
        name="time-off",
        client_session_timeout_seconds=30,
    ) as tools:
        agent = Agent(name="hr-assistant", instructions=INSTRUCTIONS, model=model, mcp_servers=[tools])
        result = await Runner.run(agent, message, max_turns=8)
    return JSONResponse({"answer": str(result.final_output)})


async def healthz(_: Request) -> PlainTextResponse:
    return PlainTextResponse("ok")


# Traces are recorded by the platform.
set_tracing_disabled(True)
app = Starlette(routes=[Route("/healthz", healthz), Route("/chat", chat, methods=["POST"])])

if __name__ == "__main__":
    uvicorn.run(app, host="0.0.0.0", port=8080)
