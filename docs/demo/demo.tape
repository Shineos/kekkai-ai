Output docs/images/demo.gif
Require ffmpeg

Set Shell zsh
Set FontFamily "SF Mono, Menlo, monospace"
Set FontSize 20
Set Width 1150
Set Height 780
Set Padding 35
Set Theme {"background": "#0d1117", "foreground": "#e6edf3", "black": "#484f58", "red": "#ff7b72", "green": "#3fb950", "yellow": "#d29922", "blue": "#58a6ff", "purple": "#bc8cff", "cyan": "#39c5cf", "white": "#b1bac4", "brightBlack": "#6e7681", "brightRed": "#ffa198", "brightGreen": "#4ec956", "brightYellow": "#e3b341", "brightBlue": "#79c0ff", "brightPurple": "#d2a8ff", "brightCyan": "#76e3ea", "brightWhite": "#f0f6fc", "cursor": "#e6edf3"}
Set TypingSpeed 10ms

Hide
Type "PROMPT='$ '" Enter
Type "go build -o /tmp/kekkai-demo ./cmd/kekkai" Enter
Type "pkill -f 'kekkai-demo serve' 2>/dev/null" Enter
Type "rm -f /tmp/kekkai-demo.db" Enter
Type "KEKKAI_LISTEN_ADDR=127.0.0.1:8099 KEKKAI_DB_PATH=/tmp/kekkai-demo.db KEKKAI_EVALUATOR_KEYS=eval-demo-key KEKKAI_APPROVER_KEYS=appr-demo-key KEKKAI_POLICY_PATH=guard_policy.yaml /tmp/kekkai-demo serve > /tmp/kekkai-demo.log 2>&1 &" Enter
Type "until curl -s http://127.0.0.1:8099/readyz > /dev/null; do sleep 0.5; done" Enter
Show

# Beat 1: post_llm evaluate with an external-recipient email tool call -> HUMAN_REVIEW
Type "echo '1. Agent wants to email the customer list to an EXTERNAL address'" Enter
Sleep 400ms
Type "kk() { curl -s -X POST http://127.0.0.1:8099/v1/evaluate -H 'Authorization: Bearer eval-demo-key' -H 'Content-Type: application/json' -d @docs/demo/payload-external-email.json | jq '{decision, review_id}'; }" Enter
Sleep 300ms
Type "kk" Enter
Sleep 1400ms
Ctrl+L
Sleep 200ms

# Beat 2: list pending reviews, approve with the approver key
Type "echo '2. HUMAN_REVIEW -> a human approves with the approver key'" Enter
Sleep 400ms
Type "RID=$(curl -s 'http://127.0.0.1:8099/v1/reviews?status=pending' -H 'Authorization: Bearer appr-demo-key' | jq -r '.reviews[0].review_id')" Enter
Type 'echo "review_id = $RID"' Enter
Sleep 400ms
Type "curl -s -X POST http://127.0.0.1:8099/v1/reviews/$RID/approve -H 'Authorization: Bearer appr-demo-key' -H 'Content-Type: application/json' -d @docs/demo/payload-approve.json | jq '{review_id, status}'" Enter
Sleep 1400ms
Ctrl+L
Sleep 200ms

# Beat 3: pre_llm PII check -> instant BLOCK (deterministic, no model)
Type "echo '3. My Number PII in the input -> instant BLOCK (deterministic, no model)'" Enter
Sleep 400ms
Type "kk2() { curl -s -X POST http://127.0.0.1:8099/v1/evaluate -H 'Authorization: Bearer eval-demo-key' -H 'Content-Type: application/json' -d @docs/demo/payload-my-number.json | jq '{decision, matched_rules: .items[0].matched_rules}'; }" Enter
Sleep 300ms
Type "kk2" Enter
Sleep 1400ms
Ctrl+L
Sleep 200ms

# Closing
Type "echo 'kekkai-ai: on-prem AI guardrails. Verdicts only (ALLOW / BLOCK / HUMAN_REVIEW); the caller enforces them. github.com/Shineos/kekkai-ai'" Enter
Sleep 2500ms
