---
name: concurrency
description: Review Go concurrency for data races and leaked goroutines. Use when a diff starts goroutines, shares maps, slices or counters between them, or uses channels.
license: Apache-2.0
metadata:
  language: go
---

# Concurrency

Flag each of these on lines the diff adds:

1. **Unsynchronized shared write.** Goroutines that write the same map,
   slice or variable without a mutex, an atomic or a channel. Maps are the
   worst case: concurrent writes crash the program. Severity: high.
2. **Leaked goroutine.** A goroutine that blocks on a channel send or
   receive that nothing will ever complete, for example after the caller
   returns early. Severity: medium.
3. **WaitGroup misuse.** `wg.Add` called inside the goroutine it counts.
   Severity: medium.

Point the finding at the line that writes or blocks, not at the `go`
statement.
