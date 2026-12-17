package transfer

import "slices"

// The wire key is scoped to a pair of devices. Retain concurrent transfers
// from other peers (and the opposite direction) when a retry replaces a job.
// All operations require the registry lock.
type taskIndex map[string][]*Task

func (m taskIndex) add(t *Task) {
	id := t.v.ID
	for i, old := range m[id] {
		if old.v.Sending == t.v.Sending && old.peerID == t.peerID {
			m[id][i] = t
			return
		}
	}
	m[id] = append(m[id], t)
}

func (m taskIndex) remove(t *Task) {
	id := t.v.ID
	rows := m[id]
	if i := slices.Index(rows, t); i >= 0 {
		if len(rows) == 1 {
			delete(m, id)
		} else {
			m[id] = slices.Delete(rows, i, i+1)
		}
	}
}

func (t *Task) current() bool { return slices.Contains(registry.tasks[t.v.ID], t) }

func (m taskIndex) all(yield func(*Task) bool) {
	for _, rows := range m {
		for _, t := range rows {
			if !yield(t) {
				return
			}
		}
	}
}

// The desktop API predates instance IDs. Never apply an ambiguous selection.
func (m taskIndex) unique(id string) *Task {
	if rows := m[id]; len(rows) == 1 {
		return rows[0]
	}
	return nil
}

func (m taskIndex) receiver(id, from string) *Task {
	var match *Task
	for _, t := range m[id] {
		if t.v.Sending || from != "" && t.peerID != from {
			continue
		}
		if match != nil {
			return nil // legacy request without a unique sender
		}
		match = t
	}
	return match
}
