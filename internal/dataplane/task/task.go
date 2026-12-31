// Package task defines how a pod of a Task agent learns which AgentTask it
// executes.
package task

// ServerPath is the path of the server's endpoint at which a sidecar waits for the
// task of its pod.
const ServerPath = "/v1/sidecar/task"

// Path is the path of the sidecar's endpoint at which the agent waits for its
// task.
const Path = "/task"

// Assignment is the task that a pod executes.
type Assignment struct {
	// Name of the AgentTask.
	Name string `json:"name"`
	// Input is the input of the AgentTask.
	Input string `json:"input"`
}
