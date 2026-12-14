package a2a

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"
)

// The pre-1.0 wire format, served on tasks/send and tasks/get so that
// clients built on the earlier protocol keep working against a Server
// that speaks A2A 1.0.

type legacyPart struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	Data     json.RawMessage `json:"data,omitempty"`
	File     *legacyFile     `json:"file,omitempty"`
	Metadata map[string]any  `json:"metadata,omitempty"`
}

type legacyFile struct {
	Name     string `json:"name,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Bytes    string `json:"bytes,omitempty"`
	URI      string `json:"uri,omitempty"`
}

type legacyMessage struct {
	Role     string         `json:"role"`
	Parts    []legacyPart   `json:"parts"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

type legacyStatus struct {
	State     string         `json:"state"`
	Message   *legacyMessage `json:"message,omitempty"`
	Timestamp *time.Time     `json:"timestamp,omitempty"`
}

type legacyArtifact struct {
	Name        string         `json:"name,omitempty"`
	Description string         `json:"description,omitempty"`
	Parts       []legacyPart   `json:"parts"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

type legacyTask struct {
	ID        string           `json:"id"`
	SessionID string           `json:"sessionId,omitempty"`
	Status    legacyStatus     `json:"status"`
	History   []legacyMessage  `json:"history,omitempty"`
	Artifacts []legacyArtifact `json:"artifacts,omitempty"`
	Metadata  map[string]any   `json:"metadata,omitempty"`
}

type legacySendParams struct {
	ID        string         `json:"id,omitempty"`
	SessionID string         `json:"sessionId,omitempty"`
	Message   legacyMessage  `json:"message"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

type legacyGetParams struct {
	ID            string `json:"id"`
	HistoryLength int    `json:"historyLength,omitempty"`
}

var legacyStates = map[TaskState]string{
	TaskStateSubmitted:     "submitted",
	TaskStateWorking:       "working",
	TaskStateInputRequired: "input-required",
	TaskStateAuthRequired:  "input-required",
	TaskStateCompleted:     "completed",
	TaskStateFailed:        "failed",
	TaskStateRejected:      "failed",
	TaskStateCanceled:      "canceled",
}

func toLegacyTask(t Task) legacyTask {
	lt := legacyTask{
		ID:        t.ID,
		SessionID: t.ContextID,
		Status:    legacyStatus{State: legacyStates[t.Status.State]},
		Metadata:  t.Metadata,
	}
	if lt.Status.State == "" {
		lt.Status.State = "unknown"
	}
	if !t.Status.Timestamp.IsZero() {
		ts := t.Status.Timestamp
		lt.Status.Timestamp = &ts
	}
	if t.Status.Message != nil {
		m := toLegacyMessage(*t.Status.Message)
		lt.Status.Message = &m
	}
	for _, m := range t.History {
		lt.History = append(lt.History, toLegacyMessage(m))
	}
	for _, a := range t.Artifacts {
		lt.Artifacts = append(lt.Artifacts, legacyArtifact{
			Name: a.Name, Description: a.Description, Parts: toLegacyParts(a.Parts), Metadata: a.Metadata,
		})
	}
	return lt
}

func toLegacyMessage(m Message) legacyMessage {
	role := "agent"
	if m.Role == RoleUser {
		role = "user"
	}
	return legacyMessage{Role: role, Parts: toLegacyParts(m.Parts), Metadata: m.Metadata}
}

func toLegacyParts(parts []Part) []legacyPart {
	out := make([]legacyPart, 0, len(parts))
	for _, p := range parts {
		lp := legacyPart{Metadata: p.Metadata}
		switch p.Kind() {
		case "raw":
			lp.Type = "file"
			lp.File = &legacyFile{Name: p.Filename, MimeType: p.MediaType, Bytes: base64.StdEncoding.EncodeToString(p.Raw)}
		case "url":
			lp.Type = "file"
			lp.File = &legacyFile{Name: p.Filename, MimeType: p.MediaType, URI: p.URL}
		case "data":
			lp.Type = "data"
			lp.Data = p.Data
		default:
			lp.Type = "text"
			lp.Text = p.Text
		}
		out = append(out, lp)
	}
	return out
}

func fromLegacyMessage(lm legacyMessage) (Message, error) {
	m := Message{Role: RoleAgent, Metadata: lm.Metadata}
	if lm.Role == "user" {
		m.Role = RoleUser
	}
	for i, lp := range lm.Parts {
		var p Part
		switch lp.Type {
		case "text", "":
			p = TextPart(lp.Text)
		case "data":
			if len(lp.Data) == 0 {
				return Message{}, fmt.Errorf("parts[%d]: data part without data", i)
			}
			p = Part{Data: lp.Data, Type: "data"}
		case "file":
			if lp.File == nil {
				return Message{}, fmt.Errorf("parts[%d]: file part without file", i)
			}
			p = Part{Filename: lp.File.Name, MediaType: lp.File.MimeType, Type: "file"}
			if lp.File.URI != "" {
				p.URL = lp.File.URI
			} else {
				raw, err := decodeBase64(lp.File.Bytes)
				if err != nil {
					return Message{}, fmt.Errorf("parts[%d]: file bytes: %w", i, err)
				}
				if raw == nil {
					raw = []byte{}
				}
				p.Raw = raw
			}
		default:
			return Message{}, fmt.Errorf("parts[%d]: unknown part type %q", i, lp.Type)
		}
		p.Metadata = lp.Metadata
		m.Parts = append(m.Parts, p)
	}
	return m, nil
}
