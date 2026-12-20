"""A ticket classifier that calls a model with the OpenAI SDK.

It knows nothing about the platform: the OpenAI client reads OPENAI_BASE_URL
and OPENAI_API_KEY from the environment. Once its pods are governed, the
platform injects both, pointing at the sidecar, which holds the real
credential and enforces the agent's limits.

POST /classify with {"text": "..."}.
"""

import os

from fastapi import FastAPI, HTTPException
from openai import APIStatusError, AsyncOpenAI
from pydantic import BaseModel

CATEGORIES = ["billing", "outage", "access", "feature-request", "other"]

client = AsyncOpenAI()
app = FastAPI()


class Ticket(BaseModel):
    text: str


class Classification(BaseModel):
    category: str


@app.get("/healthz")
async def healthz() -> dict[str, str]:
    return {"status": "ok"}


@app.post("/classify")
async def classify(ticket: Ticket) -> Classification:
    try:
        response = await client.chat.completions.create(
            model=os.environ.get("MODEL", "gpt-5-mini"),
            messages=[
                {
                    "role": "system",
                    "content": "Classify the support ticket into one of: "
                    + ", ".join(CATEGORIES)
                    + ". Answer with the category only.",
                },
                {"role": "user", "content": ticket.text},
            ],
        )
    except APIStatusError as err:  # The sidecar answers denials with 403 or 429.
        raise HTTPException(status_code=502, detail=err.message) from err
    answer = (response.choices[0].message.content or "").strip().lower()
    return Classification(category=answer if answer in CATEGORIES else "other")
