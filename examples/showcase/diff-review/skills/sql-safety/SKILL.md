---
name: sql-safety
description: Review SQL in application code for injection and resource leaks. Use when a diff builds or runs SQL queries, through database/sql or any other driver.
license: Apache-2.0
metadata:
  language: any
---

# SQL safety

Flag each of these on lines the diff adds:

1. **Query built from input.** A query string assembled with `+`,
   `fmt.Sprintf`, or string interpolation from a value that comes from a
   request, a file or a user. Severity: high. Suggest a placeholder (`$1`
   or `?`) and passing the value as an argument.
2. **Rows not closed.** `db.Query` without `defer rows.Close()` right after
   its error check. Severity: medium.
3. **Unchecked iteration error.** A `for rows.Next()` loop not followed by
   a `rows.Err()` check. Severity: low.

Identifiers (table and column names) cannot be placeholders. When a query
needs one, it must come from a fixed allowlist; see
`references/identifiers.md` for the pattern.
