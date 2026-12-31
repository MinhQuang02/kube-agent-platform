"""An operations assistant built with LangGraph, served over HTTP.

The platform injects OPENAI_BASE_URL and OPENAI_API_KEY, which point the
OpenAI client at the sidecar, and KAP_MCP_DEMO_TOOLS_URL, the sidecar's
endpoint of the demo-tools MCP server. The agent holds no credentials: the
sidecar authenticates to the model provider and authorizes every call.

POST /chat with {"message": "..."}. Each request is one run of the agent.
"""

import os
from contextlib import asynccontextmanager

from fastapi import FastAPI, HTTPException
from langchain.agents import create_agent
from langchain_mcp_adapters.client import MultiServerMCPClient
from langchain_openai import ChatOpenAI
from pydantic import BaseModel

SYSTEM_PROMPT = os.environ.get("SYSTEM_PROMPT") or (
    "You are an operations assistant. Answer with the runbooks of the knowledge base: "
    "search them, read the relevant articles and cite their IDs. Send an email only "
    "when the user asks for one."
)

state: dict = {}


@asynccontextmanager
async def lifespan(_: FastAPI):
    client = MultiServerMCPClient(
        {"demo-tools": {"transport": "streamable_http", "url": os.environ["KAP_MCP_DEMO_TOOLS_URL"]}}
    )
    tools = await client.get_tools()
    # The OpenAI client reads OPENAI_BASE_URL and OPENAI_API_KEY.
    model = ChatOpenAI(model=os.environ.get("MODEL", "gpt-5-mini"))
    state["agent"] = create_agent(model, tools, system_prompt=SYSTEM_PROMPT)
    yield


app = FastAPI(lifespan=lifespan)


class ChatRequest(BaseModel):
    message: str


class ChatResponse(BaseModel):
    answer: str


@app.get("/healthz")
async def healthz() -> dict[str, str]:
    return {"status": "ok"}


@app.post("/chat")
async def chat(request: ChatRequest) -> ChatResponse:
    try:
        result = await state["agent"].ainvoke(
            {"messages": [{"role": "user", "content": request.message}]},
            {"recursion_limit": 20},
        )
    except Exception as err:  # Denied model calls surface as API errors.
        raise HTTPException(status_code=502, detail=str(err)) from err
    return ChatResponse(answer=result["messages"][-1].content)
