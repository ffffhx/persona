package nodeproto

// WorkGuideFeatures is the optional work_guide_features field of assistant.prepare. It describes the tool
// families available to the manager's Assistant. A manager that omits it gets the base guide.
type WorkGuideFeatures struct {
	TasksKernel   bool `json:"tasks_kernel"`
	PersonalTodos bool `json:"personal_todos"`
	TaskWorkspace bool `json:"task_workspace"`
}
