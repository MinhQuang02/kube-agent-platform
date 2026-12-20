FROM python:3.13-slim@sha256:608ead88b4be5e5f73e861b3fc7cc07076c9565a907051140a252e4d7be36534

# CrewAI's own telemetry would leave the pod; the platform records the runs.
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 PIP_NO_CACHE_DIR=1 PIP_DISABLE_PIP_VERSION_CHECK=1 \
    CREWAI_DISABLE_TELEMETRY=true OTEL_SDK_DISABLED=true HOME=/tmp
WORKDIR /app
COPY requirements.txt .
RUN pip install -r requirements.txt
COPY crew.py .

USER 65532:65532
ENTRYPOINT ["python", "crew.py"]
