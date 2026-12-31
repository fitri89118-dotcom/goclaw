#!/bin/sh
set -eu

: "${PORT:=10000}"
: "${CONFIG_PATH:=/home/goclaw/.goclaw/goclaw.json5}"
: "${TELEGRAM_BOT_TOKEN:?Set TELEGRAM_BOT_TOKEN in Render Environment}"
: "${GATEWAY_AUTH_TOKEN:?Set GATEWAY_AUTH_TOKEN in Render Environment}"
: "${GEMINI_API_KEY:?Set GEMINI_API_KEY in Render Environment}"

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
    "gemini": { "kind": "gemini" }
  },
  "agents": {
    "list": [
      {
        "id": "default",
        "name": "GoClaw Assistant",
        "workspace": "/home/goclaw/.goclaw/workspace-default",
        "model": "gemini/gemini-3.5-flash-lite",
        "sandbox": "none",
        "maxTurns": 8,
        "tools": {
          "allow": ["web_search", "web_fetch", "read_file", "cron", "send_message"]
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
