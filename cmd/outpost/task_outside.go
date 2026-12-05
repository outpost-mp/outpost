package main

// Second-hand outside text: a task whose plan was held because outside text was involved (HoldReason: the
// planner read web pages, or the answer that asked for it did) may repeat that text in what it wrote or reported.
// Chats that read such a task (task_status, task_files, the finished-task report in the project chat) are marked
// like a web read. Tasks in git-cloned projects are not counted here: the project chat already marks answers that
// read their files, and counting every task there would hold nearly every plan.

// taskOutside reports whether a task may carry outside text.
func (c *Controller) taskOutside(t *Task) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.HoldReason != ""
}

func (c *Controller) taskOutsideByID(id string) bool { return c.taskOutside(c.getTask(id)) }
