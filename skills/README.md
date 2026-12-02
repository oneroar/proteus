# Skills

`proteus-stack` teaches Claude Code to write and validate a `proteus.stack.toml` for a codebase. Its body is the [agent guide](../docs/agents.md); `make guide` keeps the copies equal.

Install it for all your projects:

```sh
mkdir -p ~/.claude/skills
cp -R skills/proteus-stack ~/.claude/skills/
```

Or for one project, copy it to `.claude/skills/proteus-stack` in that repo. Without the skill, `proteus agent-guide` prints the same text for any agent.
