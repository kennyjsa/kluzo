---
version: 1
protocol: 1
description: Implements the node
harness: claude-code
model: sonnet
tools: [read, edit]
references:
  - { path: "docs/development.md", note: "Definition of Done" }
  - { path: "/abs/path.md" }
  - { path: "../up.md" }
  - { path: "docs/ok.md", note: "two\nlines" }
mcp: [kluzo_result]
output: node-result
---
Implement.
