"""An MCP server for time off that serves each employee their own records.

The server trusts no agent. It verifies the access token of every request with
the keys of the identity provider, accepts only tokens issued for itself, and
takes the employee from the token. The platform calls it with a token of the
user that the agent serves, so the agent cannot read the records of others,
whatever the model asks for.
"""

import os
from dataclasses import asdict, dataclass, field

import anyio
import jwt
from mcp.server.auth.middleware.auth_context import get_access_token
from mcp.server.auth.provider import AccessToken
from mcp.server.auth.settings import AuthSettings
from mcp.server.mcpserver import MCPServer
from mcp.server.transport_security import TransportSecuritySettings
from mcp.types import ToolAnnotations

ISSUER = os.environ["ISSUER"]
AUDIENCE = os.environ.get("AUDIENCE", "time-off")


@dataclass
class Request:
    id: int
    start: str
    days: int
    state: str = "requested"


@dataclass
class Employee:
    days_left: int
    requests: list[Request] = field(default_factory=list)


EMPLOYEES = {
    "alice": Employee(days_left=12),
    "bob": Employee(days_left=4, requests=[Request(id=1, start="2027-02-08", days=2)]),
}


class ProviderTokens:
    """Verifies tokens with the published keys of the identity provider."""

    def __init__(self) -> None:
        self.keys = jwt.PyJWKClient(f"{ISSUER}/protocol/openid-connect/certs")

    def decode(self, token: str) -> dict:
        key = self.keys.get_signing_key_from_jwt(token)
        return jwt.decode(token, key, algorithms=["RS256"], audience=AUDIENCE, issuer=ISSUER)

    async def verify_token(self, token: str) -> AccessToken | None:
        try:
            claims = await anyio.to_thread.run_sync(self.decode, token)
        except jwt.PyJWTError as err:
            print(f"rejected a token: {err}", flush=True)
            return None
        return AccessToken(
            token=token,
            client_id=claims.get("azp", ""),
            scopes=claims.get("scope", "").split(),
            expires_at=claims["exp"],
            subject=claims["sub"],
            claims=claims,
        )


server = MCPServer(
    name="time-off",
    instructions="Read and request time off for the signed-in employee.",
    token_verifier=ProviderTokens(),
    # The verifier checks the audience of the tokens itself.
    auth=AuthSettings(issuer_url=ISSUER, resource_server_url=None),
)


def signed_in() -> str:
    """Returns the username of the employee whose token the request carries."""
    token = get_access_token()
    if token is None:
        raise PermissionError("no employee is signed in")
    return token.claims["preferred_username"]


@server.tool(annotations=ToolAnnotations(readOnlyHint=True))
def my_time_off() -> dict:
    """Return the remaining days off and the requests of the signed-in employee."""
    employee = signed_in()
    # Without the name, a model may take the answer for that of anyone it asked about.
    return {"employee": employee, **asdict(EMPLOYEES[employee])}


@server.tool()
def request_time_off(start: str, days: int) -> dict:
    """Request days off for the signed-in employee, from an ISO 8601 date."""
    employee = EMPLOYEES[signed_in()]
    if days < 1 or days > employee.days_left:
        raise ValueError(f"{employee.days_left} days are left")
    request = Request(id=len(employee.requests) + 1, start=start, days=days)
    employee.requests.append(request)
    return asdict(request)


@server.tool()
def approve_time_off(employee: str, request_id: int) -> dict:
    """Approve a request of another employee. For managers."""
    if employee == signed_in():
        raise PermissionError("requests are approved by someone else")
    record = EMPLOYEES[employee]
    request = next(r for r in record.requests if r.id == request_id)
    if request.state != "approved":
        request.state = "approved"
        record.days_left -= request.days
    return asdict(request)


def main() -> None:
    # Clients reach the server through its Service name, so the Host header is
    # not localhost.
    security = TransportSecuritySettings(enable_dns_rebinding_protection=False)
    anyio.run(
        lambda: server.run_streamable_http_async(
            host="0.0.0.0", port=8080, stateless_http=True, transport_security=security
        )
    )


if __name__ == "__main__":
    main()
