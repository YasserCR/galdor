module github.com/YasserCR/galdor/providers/openai

go 1.26.12

require github.com/YasserCR/galdor v1.11.1

require github.com/google/uuid v1.6.0 // indirect

// During development the parent module is resolved from the local
// workspace. This replace is also respected when building this module
// standalone (e.g. `cd providers/openai && go test ./...`).
replace github.com/YasserCR/galdor => ../..
