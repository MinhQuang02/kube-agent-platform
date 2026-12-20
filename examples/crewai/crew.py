"""A daily runbook digest built with CrewAI, run on a schedule.

Each scheduled execution is one run. The crew reaches the model provider and
the demo-tools MCP server through the sidecar, at the URLs that the platform
injects.
"""

import os
import sys

from crewai import LLM, Agent, Crew, Process, Task
from crewai.mcp import MCPServerHTTP


def main() -> int:
    # The sidecar serves an OpenAI-compatible API. custom_openai keeps model
    # names such as vendor/model intact instead of routing on their prefix.
    llm = LLM(
        model=os.environ.get("MODEL", "gpt-5-mini"),
        base_url=os.environ["OPENAI_BASE_URL"],
        api_key=os.environ["OPENAI_API_KEY"],
        custom_openai=True,
    )
    tools = [MCPServerHTTP(url=os.environ["KAP_MCP_DEMO_TOOLS_URL"])]
    recipient = os.environ.get("DIGEST_RECIPIENT", "platform-team@example.com")

    researcher = Agent(
        role="Runbook researcher",
        goal="Find the runbooks that the on-call engineers need this week",
        backstory="You maintain the operations knowledge base.",
        llm=llm,
        mcps=tools,
        max_iter=6,
    )
    writer = Agent(
        role="Digest writer",
        goal="Write a concise digest of runbooks and send it to the team",
        backstory="You write clear notes for on-call engineers.",
        llm=llm,
        mcps=tools,
        max_iter=4,
    )
    research = Task(
        description="Search the knowledge base for deployment, database and disk runbooks "
        "and read each article you find.",
        expected_output="The ID, title and key steps of each relevant article.",
        agent=researcher,
    )
    digest = Task(
        description=f"Write a digest of the articles in at most 150 words and email it to {recipient} "
        "with the subject 'Runbook digest'.",
        expected_output="The digest that was sent.",
        agent=writer,
        context=[research],
    )
    crew = Crew(agents=[researcher, writer], tasks=[research, digest], process=Process.sequential)
    print(crew.kickoff())
    return 0


if __name__ == "__main__":
    sys.exit(main())
