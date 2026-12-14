---
name: go-errors
description: Review Go error handling. Use when a diff adds Go code that calls functions returning an error, discards results with _, or wraps and returns errors.
license: Apache-2.0
metadata:
  language: go
---

# Go error handling

Flag each of these on lines the diff adds:

1. **Ignored error.** A call whose error is assigned to `_` or not assigned
   at all, when the error changes what the code should do next: a failed
   write, close, commit, decode or parse. Severity: medium; high when data
   can be lost (a write or commit).
2. **Error dropped on return.** `return nil` (or a zero value) in a branch
   where `err != nil`. Severity: high.
3. **Context lost.** `return err` from a function that does several things,
   where the caller cannot tell which failed. Suggest
   `fmt.Errorf("doing x: %w", err)`. Severity: low.
4. **Panic on input.** `panic` or `log.Fatal` in library code for an error
   the caller could handle. Severity: medium.

Do not flag `_ =` on calls documented never to fail, such as
`(*bytes.Buffer).Write` or `(*strings.Builder).WriteString`.
