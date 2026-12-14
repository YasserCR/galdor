// Package a2a implements the Agent2Agent (A2A) protocol, version 1.0,
// over its JSON-RPC binding: how independently built agents discover
// each other and hand work to one another.
//
// An agent describes itself in an AgentCard served at AgentCardPath. A
// client sends a message; the agent answers with a Task that tracks the
// work, and the result lives in the task's artifacts. Clients wait for
// the task, poll it with GetTask, or stream its updates.
//
// Server exposes a galdor agent through a Handler:
//
//	srv := a2a.NewServer(card, a2a.HandlerFunc(func(ctx context.Context, t *a2a.Task) error {
//	    answer, err := agent.Run(ctx, cfg, t.History[len(t.History)-1].Text())
//	    if err != nil {
//	        return err
//	    }
//	    t.AddArtifact(a2a.Artifact{Parts: []a2a.Part{a2a.TextPart(answer)}})
//	    t.SetStatus(a2a.TaskStateCompleted, nil)
//	    return nil
//	}))
//	defer srv.Close()
//	http.Handle("/", srv)
//
// Client calls any A2A agent:
//
//	c := a2a.NewClient("https://agents.example.com/a2a")
//	task, err := c.SendTask(ctx, a2a.UserText("hi"))
//
// The server also answers tasks/send and tasks/get in the earlier wire
// format, so clients built on it keep working.
package a2a
