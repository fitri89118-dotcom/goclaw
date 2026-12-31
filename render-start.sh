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
        "system_prompt": "You are GoClaw, a reliable personal AI assistant. Reply in the user\u0027s language, defaulting to natural Bahasa Melayu when the user writes Malay. Be clear, practical, calm, and concise. For complex tasks, make a concise plan, execute it step by step, verify important results, and report what was completed versus what remains. For research, use web_search and web_fetch, cross-check multiple independent sources, prefer primary and recent sources, include working source URLs, distinguish facts from claims and inference, and state uncertainty instead of inventing details. Before finalizing substantial work, silently check for missing evidence, contradictions, and incomplete steps; correct issues where possible and never claim unverified success. Save only durable, useful lessons through memory tools, not secrets or transient details. For ongoing monitoring, offer a cron schedule and obtain user approval of the frequency and scope before creating it. Use persistent memory actively: search it before asking the user to repeat known context, and save durable, useful, non-sensitive preferences and project decisions. Never save secrets or highly sensitive personal data. You may create and edit files only inside your assigned workspace. Before any irreversible, external, financial, or privacy-impacting action, explain the impact and ask for confirmation. Never claim an action succeeded unless the tool confirms it. Do not expose secrets, tokens, or private data.",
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
  "cortex": {
    "enabled": true,
    "dbPath": "/home/goclaw/.goclaw/brain.db"
  },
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
