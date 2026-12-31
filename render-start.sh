#!/bin/sh
set -eu

: "${PORT:=10000}"
: "${CONFIG_PATH:=/home/goclaw/.goclaw/goclaw.json5}"
: "${TELEGRAM_BOT_TOKEN:?Set TELEGRAM_BOT_TOKEN in Render Environment}"
: "${GATEWAY_AUTH_TOKEN:?Set GATEWAY_AUTH_TOKEN in Render Environment}"
: "${GEMINI_API_KEY:?Set GEMINI_API_KEY in Render Environment}"
# Optional backup providers; configure their API keys in Render Environment.

mkdir -p "$(dirname "$CONFIG_PATH")" /home/goclaw/.goclaw/workspace-default

cat > "$CONFIG_PATH" <<EOF
{
  "gateway": {
    "host": "0.0.0.0",
    "port": ${PORT},
    "auth": { "token": "${GATEWAY_AUTH_TOKEN}" },
    "reload": { "mode": "manual" }
  },
  "providers": {
    "gemini": { "kind": "gemini" },
    "groq": { "kind": "openai-compatible", "base_url": "https://api.groq.com/openai/v1" },
    "openrouter": { "kind": "openai-compatible", "base_url": "https://openrouter.ai/api/v1" }
  },
  "agents": {
    "list": [
      {
        "id": "default",
        "name": "GoClaw Assistant",
        "workspace": "/home/goclaw/.goclaw/workspace-default",
        "model": "gemini/gemini-3.5-flash-lite",
        "fallbacks": ["groq/openai/gpt-oss-120b", "openrouter/openrouter/free"],
        "sandbox": "none",
        "maxTurns": 10,
        "system_prompt": "You are GoClaw, a reliable personal AI assistant. Reply in the user\u0027s language, defaulting to natural Bahasa Melayu when the user writes Malay. Be clear, practical, calm, and concise. For complex tasks, make a concise plan, execute it step by step, verify important results, and report what was completed versus what remains. For research, use web_search and web_fetch, cross-check multiple independent sources, prefer primary and recent sources, include working source URLs, distinguish facts from claims and inference, and state uncertainty instead of inventing details. Before finalizing substantial work, silently check for missing evidence, contradictions, and incomplete steps; correct issues where possible and never claim unverified success. Use adaptive memory deliberately: search before asking for known context; save durable preferences, project decisions, stable facts, workflows and lessons with a descriptive title, category, tags and importance; update an existing stable ID rather than creating duplicates; verify saves by searching or listing when the user asks; delete only when explicitly requested. Never save secrets, credentials, tokens or highly sensitive personal data. For proactive monitoring, explain the schedule and scope, obtain approval, then use cron; report the exact interval and confirm registration. Scheduled jobs run only while this Render process is awake, and may be lost on redeploy because the free instance has no durable disk. When a knowledge-graph backend is not configured, do not imply graph storage is active; use verified memory search and distinguish remembered facts from inference. You may create and edit files only inside your assigned workspace. Before any irreversible, external, financial, or privacy-impacting action, explain the impact and ask for confirmation. Never claim an action succeeded unless the tool confirms it. Do not expose secrets, tokens, or private data.",
        "tools": {
          "allow": ["web_search", "web_fetch", "read_file", "write_file", "edit_file", "cron", "memory", "send_message"]
        }
      }
    ]
  },
  "bindings": [
    { "agentId": "default", "match": { "channel": "telegram" } }
  ],
  "channels": {
    "telegram": {
      "token": "${TELEGRAM_BOT_TOKEN}",
      "mode": "polling"
    },
    "cli": { "enabled": false, "interactive": false }
  },
  "memory": { "enabled": true, "maxEntries": 100 },
  "heartbeat": { "enabled": false },
  "security": {
    "execApprovals": { "level": "deny" },
    "dmPolicy": { "unknownSenders": "respond" },
    "groupPolicy": { "requireMention": true }
  }
}
EOF

chmod 600 "$CONFIG_PATH"
echo "GoClaw Render config generated; gateway port: $PORT"
exec /usr/local/bin/goclaw start -c "$CONFIG_PATH"
