# Origin evidence and safe ownership

Only the existing three generic grants are selectable. All checks used
synthetic writer-shaped fixtures. Neither upstream agent was installed.
No real-world accuracy or physical human authentication is claimed.

## Kimi

Reviewed [wire type](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/wire/types.py#L37-L44),
[interactive history](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/ui/shell/prompt.py#L2078-L2093),
[import](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/ui/shell/export_import.py#L99-L110)
and [flow execution](https://github.com/MoonshotAI/kimi-cli/blob/9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82/src/kimi_cli/soul/kimisoul.py#L1954-L1964).

A directory pins the session and a wire timestamp orders the turn.
Neither supplies a matching identifier in interactive history. The shell
stores serialized content under a working-directory hash. It drops
consecutive duplicates, including across restarts, and may serialize
placeholders. There is no occurrence timestamp, channel or per-session
join key in that history. Status message IDs identify steps. They cannot
authenticate the initial input. A flow can write the same turn envelope.
The native imported-context marker now blocks promotion even if also
found in history.

- Distinct project roots require separate local grants, Git origins and
  native workspace matches. Identical bodies in distinct repositories
  do not share a witness. One shell entry reused by multiple turns in
  the same repository fails the review uniqueness check across sessions.
- Multiple identical history records leave those inputs probable. A
  resumed session, close timestamps and apparent order cannot fix that
  ambiguity. Pairing by occurrence number would misclassify flows and
  dropped repeats.
- Explicit generated, interrupted, child and service evidence takes
  precedence. If an unmarked flow has the **only** surviving wire
  occurrence of a genuine interactive text, this format cannot establish
  who caused it. Corroboration remains conditional on a complete trusted
  grant. It is inadequate authorization for unattended external inference.
- The repeat tests cover English and Russian acknowledgments, reruns,
  corrections, multiple witnesses, a generated copy and an import marker.
  The original benchmark still counts 40 corroborated at extraction and
  excludes two reused witnesses during review. No new direct inputs were
  manufactured by relaxing this rule.

## Crush

The [initial schema](https://github.com/charmbracelet/crush/blob/369836bad980770468125bd099fc034781517f52/internal/db/migrations/20250424200609_initial.sql)
and [channel migration](https://github.com/charmbracelet/crush/blob/369836bad980770468125bd099fc034781517f52/internal/db/migrations/20260921000000_add_channel_to_sessions.sql)
provide native message/session IDs, ordering, part types, parent links
and channel metadata. They do not attest interactive authorship.

The [normal writer](https://github.com/charmbracelet/crush/blob/369836bad980770468125bd099fc034781517f52/internal/agent/agent.go#L2300-L2320)
stores text, visibility, model context and attachments. The
[non-interactive entry point](https://github.com/charmbracelet/crush/blob/369836bad980770468125bd099fc034781517f52/internal/app/app.go#L368-L511)
can continue an existing session. The same role also carries
[worker reports](https://github.com/charmbracelet/crush/blob/369836bad980770468125bd099fc034781517f52/internal/agent/agent_dispatch.go#L671-L682)
and [shell results](https://github.com/charmbracelet/crush/blob/369836bad980770468125bd099fc034781517f52/internal/shell/persist_message.go#L12-L39).
Hidden content, child sessions, channel traffic, summary, shell, report
and tool records must not seed semantic cases. Missing channel does not
establish interactive use. The development fixtures include ordinary
text parts alongside hidden text, a report, parent and worker sessions
and channel rows, plus a closed WAL database regression.

All 20 reference Crush instructions remain unconfirmed. A direct URL
could support a local candidate, but the ordinary message fields cannot
distinguish a user directive from a replay by automation. No trusted
request parent is present. A parent session ID alone cannot identify the
owning request in a mixed-task session. Assistant model names and session
counters lack a unique non-overlapping request allocation. No Crush text
enters an offline provider draft and there is no automatic task credit.

## Boundaries

| Question | Required evidence |
|---|---|
| Is this a request-shaped event? | Typed native record, producer, session and message or physical position |
| Is interactive origin corroborated? | Native history witness or event-bound resume feedback and no contradictory markers |
| Does a worker belong to a prior request? | Verified request-level ownership. A child relationship alone is insufficient |
| Are resources measurable? | Closed turn or owned usage event, valid counter semantics and current source revision |
| May a task receive credit? | Current scope, admissible evidence, valid publication and one count per operation |
| May text enter a semantic draft? | Separate local privacy, project and relevance checks after extraction and deduplication |

An owned status update can contribute tokens without creating another
human instruction. Existing specialized worker paths are unchanged.
Unproven generic child usage stays unknown. An offline draft never grants
network consent. Generic collection and review both require explicit
grants and stay disabled by default.
