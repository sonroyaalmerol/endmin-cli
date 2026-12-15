package tui

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type pump struct {
	msgs chan tea.Msg
	done chan struct{}
	wg   sync.WaitGroup
}

func newPump() *pump {
	return &pump{msgs: make(chan tea.Msg, 128), done: make(chan struct{})}
}

func (p *pump) exec(cmds ...tea.Cmd) {
	for _, cmd := range cmds {
		if cmd == nil {
			continue
		}
		p.wg.Add(1)
		go func(c tea.Cmd) {
			defer p.wg.Done()
			msg := c()
			if msg == nil {
				return
			}
			select {
			case p.msgs <- msg:
			case <-p.done:
			}
		}(cmd)
	}
}

func (p *pump) stop() {
	select {
	case <-p.done:
	default:
		close(p.done)
	}
	p.wg.Wait()
}

func (p *pump) update(m Model, msg tea.Msg) Model {
	_, cmd := m.Update(msg)
	p.exec(cmd)
	return m
}

func (p *pump) wait(t *testing.T, m Model, cond func(Model) bool, timeout time.Duration) Model {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		if cond(m) {
			return m
		}
		select {
		case msg := <-p.msgs:
			if batch, ok := msg.(tea.BatchMsg); ok {
				p.exec(batch...)
				continue
			}
			m = p.update(m, msg)
		case <-deadline.C:
			t.Fatalf("timed out waiting for the run; busy=%v committed=%q view=%q", m.working(), stripped(strings.Join(m.committed, "\n")), stripped(m.View().Content))
			return m
		}
	}
}

func TestIntegrationRealCoreRun(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{
		Delay:         5 * time.Millisecond,
		MessageChunks: []string{"Hello", " from the agent"},
	})
	c, err := core.New(
		core.WithAgentDir(t.TempDir()),
		core.WithStarter(starter.Starter()),
		core.WithLogger(slog.New(slog.DiscardHandler)),
		core.WithCancelGrace(500*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	m := New(t.Context(), Options{
		Backend: CoreBackend(c),
		Cwd:     testkit.GitRepo(t),
		Home:    t.TempDir(),
		Files: func(context.Context, string) ([]string, error) {
			return []string{"main.go"}, nil
		},
		Branch: func(string) string { return "main" },
	})
	m.ed.focus()

	p := newPump()
	t.Cleanup(p.stop)
	t.Cleanup(m.shutdown)

	m.ed.setValue("Ship the parser rewrite")
	m = p.update(m, enterKey())

	m = p.wait(t, m, func(model Model) bool {
		committed := stripped(strings.Join(model.committed, "\n"))
		return !model.working() && strings.Contains(committed, "Hello from the agent")
	}, 20*time.Second)

	if got := len(c.Runs()); got != 1 {
		t.Fatalf("runs = %d, want 1", got)
	}
	if m.run == nil {
		t.Fatal("the run should still be attached")
	}
	committed := stripped(strings.Join(m.committed, "\n"))
	if !strings.Contains(committed, "Ship the parser rewrite") {
		t.Fatalf("committed = %q", committed)
	}
	if !strings.Contains(committed, "Hello from the agent") {
		t.Fatalf("committed = %q", committed)
	}
}
