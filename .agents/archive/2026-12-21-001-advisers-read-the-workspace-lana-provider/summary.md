# Advisers read the workspace; Lana provider

status: archived
previous_status: active
archived_at: 2026-12-21T12:15:16Z

Summary:
- decisions: 0
- handoffs: 0
- verification records: 3
- run activity records: 0
- findings open: 0
- findings fixed: 0
- findings verified: 0

## Scope

Fix agents advise so every configured CLI can take part: advisers run with the workspace as working directory (writes still denied by the OS sandbox and checked by manifest), Claude advisers get read-only file tools, Cursor advisers pass --trust and ask mode, and lana is a built-in provider modelled on codex for adviser and role runs. Supervisor edits directly because the adviser loop itself is broken (advisers could not read the workspace, Cursor stopped at a trust prompt, lana was excluded as an unverifiable cmd adviser).

## Final Status

Implemented, reviewed by Codex and agy (Neon), review fixes applied. Live check in a quiet scratch workspace: codex proposed; agy, claude, Cursor and lana critiques all parsed; round scored. Installed locally (make install). Pending: Smart's review; nothing committed.

## Reviewer Verification

- go test ./... passes after critique parsing accepts Cursor-glued and json-labelled fences ## Command $ [cache env] go test ./... exit: 0 ``` ok github.com/mekilis/agents (cached) ok github.com/mekilis/agents/cmd/agents 0.454s ok github.com/mekilis/agents/internal/app 13.977s ...
- go test ./... passes after review fixes (Claude adviser isolation flags, bwrap chdir guard, lana fallback and settings tests) ## Command $ [cache env] go test ./... exit: 0 ``` ok github.com/mekilis/agents ...

Detailed transient chunks remain available in git history.
