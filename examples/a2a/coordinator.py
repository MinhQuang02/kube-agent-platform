"""An incident coordinator that delegates to the runbook expert over A2A.

The coordinator has no tools of its own to read the runbooks. It calls the
expert at KAP_A2A_RUNBOOK_EXPERT_URL, the endpoint of its sidecar for the agent
that its Agent resource grants. The A2A client needs no credential: the sidecar
adds the identity of the agent to the call.
"""

import asyncio
import os
import sys

from a2a.client import ClientConfig, create_client
from a2a.helpers import get_stream_response_text, new_text_message
from a2a.types import Role, SendMessageRequest
from agents import (
    Agent,
    OpenAIChatCompletionsModel,
    Runner,
    function_tool,
    set_tracing_disabled,
)
from httpx import AsyncClient
from openai import AsyncOpenAI

INSTRUCTIONS = (
    "You coordinate the response to incidents. Ask the runbook expert how to handle the "
    "incident, then write a plan with an owner role and a deadline for each step."
)


@function_tool
async def ask_runbook_expert(question: str) -> str:
    """Asks the runbook expert how to handle an incident."""
    async with AsyncClient(timeout=120) as http:
        config = ClientConfig(streaming=False, httpx_client=http)
        client = await create_client(os.environ["KAP_A2A_RUNBOOK_EXPERT_URL"], config)
        request = SendMessageRequest(message=new_text_message(question, role=Role.ROLE_USER))
        answers = [get_stream_response_text(r) async for r in client.send_message(request)]
    return "\n".join(answers)


async def main() -> int:
    task = os.environ.get("KAP_TASK_INPUT", "").strip()
    if not task:
        print("KAP_TASK_INPUT is empty", file=sys.stderr)
        return 2
    set_tracing_disabled(True)
    agent = Agent(
        name="incident-coordinator",
        instructions=INSTRUCTIONS,
        model=OpenAIChatCompletionsModel(
            model=os.environ.get("MODEL", "gpt-5-mini"), openai_client=AsyncOpenAI()
        ),
        tools=[ask_runbook_expert],
    )
    result = await Runner.run(agent, task, max_turns=8)
    print(result.final_output)
    return 0


if __name__ == "__main__":
    sys.exit(asyncio.run(main()))
