# Dynamic identifiers

Placeholders carry values, not identifiers. When the column to sort by
comes from a request, map it through a fixed allowlist:

```go
var sortColumns = map[string]string{"name": "name", "created": "created_at"}

col, ok := sortColumns[req.Sort]
if !ok {
    return errBadSort
}
query := "SELECT id, name FROM users ORDER BY " + col
```

Concatenating `col` is safe here because it can only be one of the
allowlist's values. Do not flag it.
