module github.com/YasserCR/galdor/examples

go 1.26.12

require (
	github.com/YasserCR/galdor v1.12.0
	github.com/YasserCR/galdor/memory/okf v1.12.0
	github.com/YasserCR/galdor/memory/sqlite v1.12.0
	github.com/YasserCR/galdor/providerset v1.12.0
	go.opentelemetry.io/otel v1.48.0
	go.opentelemetry.io/otel/exporters/stdout/stdouttrace v1.43.0
	go.opentelemetry.io/otel/sdk v1.48.0
	go.opentelemetry.io/otel/trace v1.48.0
)

require (
	github.com/YasserCR/galdor/providers/anthropic v1.12.0 // indirect
	github.com/YasserCR/galdor/providers/bedrock v1.12.0 // indirect
	github.com/YasserCR/galdor/providers/deepseek v1.12.0 // indirect
	github.com/YasserCR/galdor/providers/google v1.12.0 // indirect
	github.com/YasserCR/galdor/providers/openai v1.12.0 // indirect
	github.com/aws/aws-sdk-go-v2 v1.49.1 // indirect
	github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream v1.7.30 // indirect
	github.com/aws/aws-sdk-go-v2/config v1.33.30 // indirect
	github.com/aws/aws-sdk-go-v2/credentials v1.21.11 // indirect
	github.com/aws/aws-sdk-go-v2/feature/ec2/imds v1.20.13 // indirect
	github.com/aws/aws-sdk-go-v2/internal/configsources v1.5.16 // indirect
	github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.8.16 // indirect
	github.com/aws/aws-sdk-go-v2/internal/v4a v1.5.16 // indirect
	github.com/aws/aws-sdk-go-v2/service/bedrockruntime v1.65.0 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.13.28 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.14.16 // indirect
	github.com/aws/aws-sdk-go-v2/service/signin v1.15.0 // indirect
	github.com/aws/aws-sdk-go-v2/service/sso v1.40.0 // indirect
	github.com/aws/aws-sdk-go-v2/service/ssooidc v1.45.0 // indirect
	github.com/aws/aws-sdk-go-v2/service/sts v1.56.1 // indirect
	github.com/aws/smithy-go v1.30.0 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/otel/log v1.48.0 // indirect
	go.opentelemetry.io/otel/metric v1.48.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/sys v0.50.0 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
	modernc.org/sqlite v1.64.0 // indirect
)

replace (
	github.com/YasserCR/galdor => ..
	github.com/YasserCR/galdor/memory/okf => ../memory/okf
	github.com/YasserCR/galdor/memory/sqlite => ../memory/sqlite
	github.com/YasserCR/galdor/providers/anthropic => ../providers/anthropic
	github.com/YasserCR/galdor/providers/bedrock => ../providers/bedrock
	github.com/YasserCR/galdor/providers/deepseek => ../providers/deepseek
	github.com/YasserCR/galdor/providers/google => ../providers/google
	github.com/YasserCR/galdor/providers/openai => ../providers/openai
	github.com/YasserCR/galdor/providerset => ../providerset
)
