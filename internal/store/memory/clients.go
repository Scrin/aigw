package memory

import (
	"context"
	"slices"
	"sort"
	"time"

	"github.com/Scrin/aigw/internal/store"
)

func (o *open) Clients() store.Clients { return memClients{o.s} }

type memClients struct{ s *Store }

func clone(c store.Client) store.Client {
	c.Backends = cloneOrNil(c.Backends)
	c.ModelsInclude = cloneOrNil(c.ModelsInclude)
	c.ModelsExclude = cloneOrNil(c.ModelsExclude)
	c.Spending = c.Spending.Clone()
	c.Tokens = slices.Clone(c.Tokens)
	if c.Basic != nil {
		b := *c.Basic
		c.Basic = &b
	}
	if c.MaxRequestBody != nil {
		n := *c.MaxRequestBody
		c.MaxRequestBody = &n
	}
	if c.SeesCosts != nil {
		b := *c.SeesCosts
		c.SeesCosts = &b
	}
	return c
}

func cloneOrNil(s []string) []string {
	if s == nil {
		return nil
	}
	return append([]string{}, s...)
}

func (m memClients) List(ctx context.Context) ([]store.Client, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	var out []store.Client
	for _, c := range m.s.clients {
		out = append(out, clone(c))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, m.s.revision, nil
}

func (m memClients) Revision(ctx context.Context) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	return m.s.revision, nil
}

// taken reports whether c's name (when checking a new client), a token hash or its username is another client's.
// Under m.s.mu.
func (m memClients) taken(c store.Client, isNew bool) bool {
	if _, ok := m.s.clients[c.Name]; ok && isNew {
		return true
	}
	for name, o := range m.s.clients {
		if name == c.Name {
			continue
		}
		for _, t := range c.Tokens {
			for _, ot := range o.Tokens {
				if t.Hash == ot.Hash || t.ID == ot.ID {
					return true
				}
			}
		}
		if c.Basic != nil && o.Basic != nil && c.Basic.Username == o.Basic.Username {
			return true
		}
	}
	return false
}

func (m memClients) write(a store.AuditEntry) {
	m.s.revision++
	m.record(a)
}

func (m memClients) record(a store.AuditEntry) {
	a.ID = int64(len(m.s.audit)) + 1
	if n := len(m.s.audit); n > 0 {
		a.ID = m.s.audit[n-1].ID + 1
	}
	m.s.audit = append(m.s.audit, a)
}

func (m memClients) Create(ctx context.Context, c store.Client, a store.AuditEntry) (store.Client, error) {
	if err := ctx.Err(); err != nil {
		return c, err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	if m.taken(c, true) {
		return c, store.Errorf(store.ErrConflict, "a client with that name, token or username is kept already")
	}
	c.Revision = 1
	m.s.clients[c.Name] = clone(c)
	m.write(a)
	return c, nil
}

func (m memClients) Update(ctx context.Context, c store.Client, ifRevision int64, a store.AuditEntry) (store.Client, error) {
	if err := ctx.Err(); err != nil {
		return c, err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	old, ok := m.s.clients[c.Name]
	switch {
	case !ok:
		return c, store.Errorf(store.ErrNotFound, "no client %q is kept", c.Name)
	case old.Revision != ifRevision:
		return c, store.Errorf(store.ErrConflict, "client %s changed since it was read", c.Name)
	case m.taken(c, false):
		return c, store.Errorf(store.ErrConflict, "a token or username of another client")
	}
	c.Revision = ifRevision + 1
	c.Created, c.CreatedBy = old.Created, old.CreatedBy
	m.s.clients[c.Name] = clone(c)
	m.write(a)
	return c, nil
}

func (m memClients) Delete(ctx context.Context, name string, ifRevision int64, a store.AuditEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	old, ok := m.s.clients[name]
	switch {
	case !ok:
		return store.Errorf(store.ErrNotFound, "no client %q is kept", name)
	case old.Revision != ifRevision:
		return store.Errorf(store.ErrConflict, "client %s changed since it was read", name)
	}
	delete(m.s.clients, name)
	m.write(a)
	return nil
}

func (m memClients) Record(ctx context.Context, a store.AuditEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	m.record(a)
	return nil
}

func (m memClients) Audit(ctx context.Context, q store.AuditQuery) ([]store.AuditEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	var out []store.AuditEntry
	for i := len(m.s.audit) - 1; i >= 0 && len(out) < q.Limit; i-- {
		if a := m.s.audit[i]; q.Before <= 0 || a.ID < q.Before {
			out = append(out, a)
		}
	}
	return out, nil
}

func (m memClients) PruneAudit(ctx context.Context, before time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	kept := m.s.audit[:0]
	n := 0
	for _, a := range m.s.audit {
		if a.At.Before(before) {
			n++
			continue
		}
		kept = append(kept, a)
	}
	m.s.audit = kept
	return n, nil
}
