"""An incident summarizer built with the OpenAI Agents SDK, run as a task.

The platform starts one pod per AgentTask and passes the task's input in
KAP_TASK_INPUT. The OpenAI client reads OPENAI_BASE_URL and OPENAI_API_KEY,
which the platform points at the sidecar, and the demo-tools MCP server is
reached through the sidecar at KAP_MCP_DEMO_TOOLS_URL.
"""

import asyncio
import os
import sys

from agents import Agent, OpenAIChatCompletionsModel, Runner, set_tracing_disabled
from agents.mcp import MCPServerStreamableHttp
from openai import AsyncOpenAI

INSTRUCTIONS = (
    "You prepare incident handover notes. Find the runbooks that apply to the incident, "
    "read them, and write a short summary with the steps to follow and the IDs of the "
    "articles you used. If the task asks for a notification, email the summary."
)


async def main() -> int:
    task = os.environ.get("KAP_TASK_INPUT", "").strip()
    if not task:
        print("KAP_TASK_INPUT is empty", file=sys.stderr)
        return 2

    # Chat Completions is served by every OpenAI-compatible API, and model
    # names such as vendor/model are passed through unchanged. Traces are
    # recorded by the platform rather than exported to the OpenAI platform.
    model = OpenAIChatCompletionsModel(
        model=os.environ.get("MODEL", "gpt-5-mini"),
        openai_client=AsyncOpenAI(),
    )
    set_tracing_disabled(True)

    async with MCPServerStreamableHttp(
        params={"url": os.environ["KAP_MCP_DEMO_TOOLS_URL"]},
        name="demo-tools",
        client_session_timeout_seconds=30,
    ) as tools:
        agent = Agent(
            name="incident-summarizer",
            instructions=INSTRUCTIONS,
            model=model,
            mcp_servers=[tools],
        )
        result = await Runner.run(agent, task, max_turns=12)
    print(result.final_output)
    return 0


if __name__ == "__main__":
    sys.exit(asyncio.run(main()))
