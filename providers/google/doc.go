// Package google implements the galdor Provider abstraction against
// Google's Gemini API (the AI Studio / Generative Language surface,
// /v1beta/models/{model}:generateContent).
//
// It speaks the raw HTTP wire format without depending on a third-party
// SDK. The adapter is dedicated rather than reusing the openai
// provider because Gemini's request shape (contents/parts, dedicated
// systemInstruction field, role=model instead of assistant, function
// calls without IDs) is fundamentally different from Chat Completions.
//
//	p, err := google.New(google.Config{
//	    APIKey: os.Getenv("GOOGLE_API_KEY"), // AIza... from AI Studio
//	})
//	if err != nil {
//	    return err
//	}
//	resp, err := p.Generate(ctx, provider.Request{
//	    Model:    "gemini-3.8-flash",
//	    Messages: []schema.Message{schema.UserMessage("hello")},
//	})
//
// Google Search, URL context and code execution run as provider tools
// (provider.Request.ProviderTools). For Vertex AI (the GCP-authenticated
// surface) and safety configuration, see the package's README.
package google
