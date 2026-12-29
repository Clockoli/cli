# AI Record v1 reader fixture

Two requests share a single verified Hermes session counter. Both are attributed to the same fictional issue. The first operation crosses midnight UTC, so it remains under the request's start date, December 22. The second operation overlaps the first by ten seconds.

Expected unique and per-task totals are two requests, 45,000 ms cumulative execution, 35,000 ms union of intervals, and 100 native tokens. The 70 cached input tokens and 30 output tokens include the categories shown in the counters. The 10 reasoning tokens are included in output. The session counter is stored once with both proof dependencies. Both requests have unknown individual token usage.
