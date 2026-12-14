// Package temporalagent runs a galdor agent as a Temporal workflow, so a
// long run survives crashes, deploys and restarts.
//
// The workflow holds the ReAct loop and the conversation. Each model
// call and each tool call is an activity that runs on a worker, where
// the provider, its credentials and the tools live:
//
//	acts, err := temporalagent.NewActivities(temporalagent.ActivitiesConfig{
//		Provider: anthropic.New(...), Tools: registry,
//	})
//	w := worker.New(c, "agents", worker.Options{})
//	temporalagent.Register(w, acts, temporalagent.WorkflowOptions{})
//
// Start a run from any client:
//
//	run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{TaskQueue: "agents"},
//		temporalagent.WorkflowName, temporalagent.Input{
//			Model:    "claude-sonnet-5-5",
//			Messages: []schema.Message{schema.UserMessage("Reconcile last month's invoices")},
//			ApprovalTools: []string{"issue_refund"},
//		})
//
// A call to a tool named in ApprovalTools waits for a decision. Read the
// waiting calls with the StateQuery query and answer each with the
// ApproveUpdate update; the update is rejected for a call ID that is not
// waiting.
//
// Retries are Temporal's: a failed model call is retried by the
// activity's retry policy, except failures a retry cannot fix (bad
// credentials, invalid requests, a full context window, a reply an
// output guard blocked), which are non-retryable application errors of
// type ErrTypeModel or ErrTypeBlocked. Turn off the provider's own
// retries so they do not stack.
//
// Every model call carries the whole conversation as its input, and
// Temporal caps a payload at 2 MB by default. For long runs, set
// ActivitiesConfig.Compact and Input.Compact, or configure external
// payload storage on the client and worker.
//
// Input guards are not run by the workflow; run them on the user's
// message before starting it.
package temporalagent
