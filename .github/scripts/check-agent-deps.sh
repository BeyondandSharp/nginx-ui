#!/usr/bin/env bash
# Fail when the agent binary links a controller-only dependency. The agent is
# meant to stay small and DB-free; a new import that pulls Gin, GORM, lego,
# Docker, Bleve, MCP, OpenAI, SFTP, or a controller package is a regression.
set -euo pipefail

cd "$(dirname "$0")/../.."

deps="$(GOWORK=off go list -deps -tags=unembed,agent ./cmd/agent)"
forbidden='gin-gonic/gin|gorm\.io/|go-acme/lego|docker/docker|blevesearch|mark3labs/mcp-go|sashabaranov/go-openai|pkg/sftp|Nginx-UI/model|Nginx-UI/query|Nginx-UI/api|Nginx-UI/router|Nginx-UI/settings|Nginx-UI/internal/helper'

if matches="$(printf '%s\n' "$deps" | grep -E "$forbidden")"; then
  echo "agent dependency guard failed; forbidden packages linked:" >&2
  printf '%s\n' "$matches" >&2
  exit 1
fi

echo "agent dependency guard passed"
