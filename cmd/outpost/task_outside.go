package main

// Second-hand outside text: a task whose planner read web pages (HoldReason) or whose project was cloned from a
// git address holds text an outsider may have written, and whatever it wrote or reported may repeat it. Chats that
// read such a task (task_status, task_files, the finished-task report in the project chat) are marked like a web read.

// taskOutside reports whether a task may carry outside text.
func (c *Controller) taskOutside(t *Task) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	held, pid := t.HoldReason != "", t.ProjectID
	t.mu.Unlock()
	if held {
		return true
	}
	if pid == "" {
		return false
	}
	p := c.getProject(pid)
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.GitURL != ""
}

func (c *Controller) taskOutsideByID(id string) bool { return c.taskOutside(c.getTask(id)) }
