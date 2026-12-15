package google

import "encoding/json"

// Wire types mirror the Gemini REST API at
// /v1beta/models/{model}:generateContent. They are intentionally kept
// separate from galdor's shared schema so changes to the wire format
// never leak upward.

type generateRequest struct {
	Contents          []wireContent      `json:"contents"`
	SystemInstruction *wireContent       `json:"systemInstruction,omitempty"`
	Tools             []wireTool         `json:"tools,omitempty"`
	ToolConfig        *wireToolConfig    `json:"toolConfig,omitempty"`
	GenerationConfig  *wireGenerationCfg `json:"generationConfig,omitempty"`
	SafetySettings    []wireSafety       `json:"safetySettings,omitempty"`
	CachedContent     string             `json:"cachedContent,omitempty"`
}

// wireContent is one turn in the conversation. Gemini uses "user" and
// "model" as roles; the systemInstruction field at the request level
// carries the system prompt instead of a role.
type wireContent struct {
	Role  string     `json:"role,omitempty"`
	Parts []wirePart `json:"parts"`
}

// wirePart encodes the variants of a content part. Only the fields
// relevant to the active variant are populated.
type wirePart struct {
	// Text content.
	Text string `json:"text,omitempty"`

	// Inline binary data (images, audio, etc.).
	InlineData *wireBlob `json:"inlineData,omitempty"`

	// Reference to an uploaded file (not used directly by this adapter;
	// kept for response decoding).
	FileData *wireFileData `json:"fileData,omitempty"`

	// Function call emitted by the model.
	FunctionCall *wireFunctionCall `json:"functionCall,omitempty"`

	// Function response from the caller back to the model.
	FunctionResponse *wireFunctionResponse `json:"functionResponse,omitempty"`

	// Thought summary part (Gemini 2.5 thinking models). When true, the
	// part's Text is surfaced as a schema.ContentTypeThinking part.
	Thought bool `json:"thought,omitempty"`

	// ThoughtSignature is the opaque token Gemini attaches to a part —
	// functionCall parts above all — and requires back on that part when
	// the turn is replayed. Gemini 3 rejects a request whose functionCall
	// arrives without the signature it was sent with.
	ThoughtSignature string `json:"thoughtSignature,omitempty"`

	// Built-in tool parts: code the model ran and its result, and the
	// calls and responses of other built-in tools, which the response
	// carries when toolConfig.includeServerSideToolInvocations is set.
	ExecutableCode      *wireExecutableCode `json:"executableCode,omitempty"`
	CodeExecutionResult *wireCodeResult     `json:"codeExecutionResult,omitempty"`
	ToolCall            *wireServerCall     `json:"toolCall,omitempty"`
	ToolResponse        *wireServerResponse `json:"toolResponse,omitempty"`

	// raw is the part as the API sent it. A part with raw set is sent
	// back as is, with its thought signature.
	raw json.RawMessage
}

// UnmarshalJSON keeps the part's raw form alongside its decoded fields.
func (p *wirePart) UnmarshalJSON(data []byte) error {
	type plain wirePart
	var v plain
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*p = wirePart(v)
	p.raw = append(json.RawMessage(nil), data...)
	return nil
}

// MarshalJSON sends a part that carries its raw form as is.
func (p wirePart) MarshalJSON() ([]byte, error) {
	if len(p.raw) > 0 {
		return p.raw, nil
	}
	type plain wirePart
	return json.Marshal(plain(p))
}

type wireExecutableCode struct {
	Language string `json:"language,omitempty"`
	Code     string `json:"code"`
	ID       string `json:"id,omitempty"`
}

type wireCodeResult struct {
	Outcome string `json:"outcome,omitempty"`
	Output  string `json:"output,omitempty"`
	ID      string `json:"id,omitempty"`
}

type wireServerCall struct {
	ToolType string          `json:"toolType,omitempty"`
	Args     json.RawMessage `json:"args,omitempty"`
	ID       string          `json:"id,omitempty"`
}

type wireServerResponse struct {
	ToolType string          `json:"toolType,omitempty"`
	Response json.RawMessage `json:"response,omitempty"`
	ID       string          `json:"id,omitempty"`
}

type wireBlob struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"` // base64
}

type wireFileData struct {
	MimeType string `json:"mimeType"`
	FileURI  string `json:"fileUri"`
}

type wireFunctionCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type wireFunctionResponse struct {
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response"`
}

type wireTool struct {
	FunctionDeclarations []wireFuncDecl `json:"functionDeclarations,omitempty"`

	// native is a built-in tool's declaration, sent in place of the
	// field above.
	native json.RawMessage
}

// MarshalJSON sends a built-in tool's declaration as is.
func (t wireTool) MarshalJSON() ([]byte, error) {
	if len(t.native) > 0 {
		return t.native, nil
	}
	type plain wireTool
	return json.Marshal(plain(t))
}

// wireFuncDecl declares a function tool. The parameters go in
// parametersJsonSchema, which takes JSON Schema as is; the older
// "parameters" field takes only an OpenAPI subset and rejects keywords
// such as additionalProperties.
type wireFuncDecl struct {
	Name                 string          `json:"name"`
	Description          string          `json:"description,omitempty"`
	ParametersJSONSchema json.RawMessage `json:"parametersJsonSchema,omitempty"`
}

type wireToolConfig struct {
	FunctionCallingConfig *wireFCCfg `json:"functionCallingConfig,omitempty"`

	// IncludeServerSideToolInvocations returns built-in tool calls and
	// responses as parts. Required to combine built-in tools with
	// function calling.
	IncludeServerSideToolInvocations bool `json:"includeServerSideToolInvocations,omitempty"`
}

type wireFCCfg struct {
	Mode                 string   `json:"mode,omitempty"` // "AUTO", "ANY", "NONE"
	AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
}

type wireGenerationCfg struct {
	Temperature      *float64         `json:"temperature,omitempty"`
	TopP             *float64         `json:"topP,omitempty"`
	TopK             *int             `json:"topK,omitempty"`
	MaxOutputTokens  *int             `json:"maxOutputTokens,omitempty"`
	StopSequences    []string         `json:"stopSequences,omitempty"`
	ResponseMIMEType string           `json:"responseMimeType,omitempty"`
	ResponseSchema   json.RawMessage  `json:"responseJsonSchema,omitempty"` // JSON Schema as is; "responseSchema" takes only an OpenAPI subset
	ThinkingConfig   *wireThinkingCfg `json:"thinkingConfig,omitempty"`
}

// wireThinkingCfg controls thinking. IncludeThoughts asks the model to
// return its thought summaries; ThinkingLevel ("low", "medium", "high",
// ...) sets the depth on Gemini 3 and later; ThinkingBudget caps the
// reasoning tokens, the Gemini 2.5 control (omitted = the model's dynamic
// default).
type wireThinkingCfg struct {
	IncludeThoughts bool   `json:"includeThoughts,omitempty"`
	ThinkingLevel   string `json:"thinkingLevel,omitempty"`
	ThinkingBudget  *int   `json:"thinkingBudget,omitempty"`
}

type wireSafety struct {
	Category  string `json:"category"`
	Threshold string `json:"threshold"`
}

// generateResponse is the body of a successful non-streaming call, and
// also a single server-sent frame on the streaming endpoint. Error is
// populated only on a streamed error frame: Gemini's SSE stream can
// deliver {"error":{...}} mid-stream instead of closing cleanly, and it
// must be surfaced rather than swallowed (see streamReader.Recv).
type generateResponse struct {
	Candidates     []wireCandidate     `json:"candidates"`
	UsageMetadata  wireUsage           `json:"usageMetadata"`
	ModelVersion   string              `json:"modelVersion"`
	ResponseID     string              `json:"responseId,omitempty"`
	PromptFeedback *wirePromptFeedback `json:"promptFeedback,omitempty"`
	Error          *wireErrorBody      `json:"error,omitempty"`
}

type wireCandidate struct {
	Content       wireContent  `json:"content"`
	FinishReason  string       `json:"finishReason"`
	SafetyRatings []wireRating `json:"safetyRatings,omitempty"`
	Index         int          `json:"index"`

	// GroundingMetadata and URLContextMetadata describe what Google
	// Search and URL context did for the reply.
	GroundingMetadata  *wireGrounding  `json:"groundingMetadata,omitempty"`
	URLContextMetadata *wireURLContext `json:"urlContextMetadata,omitempty"`
}

type wireGrounding struct {
	WebSearchQueries []string `json:"webSearchQueries,omitempty"`
	GroundingChunks  []struct {
		Web *struct {
			URI   string `json:"uri"`
			Title string `json:"title"`
		} `json:"web,omitempty"`
	} `json:"groundingChunks,omitempty"`
	GroundingSupports []struct {
		Segment struct {
			PartIndex  int    `json:"partIndex"`
			StartIndex int    `json:"startIndex"`
			EndIndex   int    `json:"endIndex"`
			Text       string `json:"text"`
		} `json:"segment"`
		GroundingChunkIndices []int `json:"groundingChunkIndices"`
	} `json:"groundingSupports,omitempty"`
}

type wireURLContext struct {
	URLMetadata []struct {
		RetrievedURL       string `json:"retrievedUrl"`
		URLRetrievalStatus string `json:"urlRetrievalStatus"`
	} `json:"urlMetadata,omitempty"`
}

type wirePromptFeedback struct {
	BlockReason   string       `json:"blockReason,omitempty"`
	SafetyRatings []wireRating `json:"safetyRatings,omitempty"`
}

type wireRating struct {
	Category    string `json:"category"`
	Probability string `json:"probability"`
	Blocked     bool   `json:"blocked,omitempty"`
}

type wireUsage struct {
	PromptTokenCount        int `json:"promptTokenCount"`
	CandidatesTokenCount    int `json:"candidatesTokenCount"`
	TotalTokenCount         int `json:"totalTokenCount"`
	CachedContentTokenCount int `json:"cachedContentTokenCount,omitempty"`
	ThoughtsTokenCount      int `json:"thoughtsTokenCount,omitempty"`
}

// errorResponse is the shape Google APIs return on 4xx/5xx.
//
// Documented at
// https://cloud.google.com/apis/design/errors#error_model
//
// Details often carries the canonical reason (e.g. "API_KEY_INVALID")
// when the status field is too coarse. Google returns 400 +
// status="INVALID_ARGUMENT" for invalid API keys, with the real
// classification only in details[].reason.
type errorResponse struct {
	Error wireErrorBody `json:"error"`
}

// wireErrorBody is the google.rpc-style error block, shared by the HTTP
// error response and the in-stream error frame.
type wireErrorBody struct {
	Code    int               `json:"code"`
	Message string            `json:"message"`
	Status  string            `json:"status"`
	Details []wireErrorDetail `json:"details,omitempty"`
}

// wireErrorDetail captures the subset of google.rpc.* detail messages the
// adapter needs to classify errors. Unknown @type entries are ignored.
type wireErrorDetail struct {
	Type   string `json:"@type"`
	Reason string `json:"reason"`
}
