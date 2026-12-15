// Package deepseek implements the galdor Provider abstraction against
// DeepSeek's native Chat Completions API (https://api.deepseek.com).
//
// It speaks the raw HTTP wire format without a third-party SDK. Beyond
// what an OpenAI-compatible client covers, it handles what DeepSeek adds
// to that API:
//
//   - Thinking is off unless provider.Request.Reasoning enables it, as in
//     every galdor adapter; DeepSeek itself thinks by default. Effort is
//     sent as reasoning_effort.
//
//   - The model's thinking (reasoning_content) goes back on every earlier
//     assistant turn, which DeepSeek requires when the request has tools.
//
//   - Web search (schema.ProviderToolWebSearch, deepseek_web_search) and
//     URL reading (schema.ProviderToolWebFetch, deepseek_read_url) run as
//     provider tools on models that offer them, such as deepseek-flash.
//     Their steps come back as provider tool parts and go back unchanged;
//     the reply's citations come back as the text part's Grounding, at
//     byte offsets.
//
//   - With function tools, web search runs through a function: DeepSeek
//     takes the two together only in thinking mode, and its model often
//     skipped the search when a turn also needed a function. The model is
//     given a web_search function next to the caller's, and the adapter
//     answers each call with a separate request holding only web search.
//     The caller sees those searches as provider tool parts, with the
//     pages they cited as Sources.
//
//   - Prompt cache hits are reported in Usage.CacheReadTokens.
//
//   - A JSON schema response format is sent as JSON object output with
//     the schema in a system message, the way DeepSeek's JSON mode asks
//     for it: the reply is a JSON object, not checked against the schema.
//
//     p, err := deepseek.New(deepseek.Config{APIKey: os.Getenv("DEEPSEEK_API_KEY")})
//     if err != nil {
//     return err
//     }
//     resp, err := p.Generate(ctx, provider.Request{
//     Model:         "deepseek-flash",
//     Messages:      []schema.Message{schema.UserMessage("What changed in Go this month?")},
//     ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}},
//     })
package deepseek
