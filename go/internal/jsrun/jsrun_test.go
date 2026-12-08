package jsrun

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/browser-use/ui-harness/go/internal/helpers"
)

func fakeDaemon(t *testing.T) *[]helpers.M {
	t.Helper()
	t.Setenv("BH_AGENT_ID", "none") // these tests count requests; agent tabs add a lookup
	var reqs []helpers.M
	saved, savedRequire := newHelpers, requireDaemon
	requireDaemon = func(string) error { return nil }
	t.Cleanup(func() { newHelpers, requireDaemon = saved, savedRequire })
	newHelpers = func(name string) *helpers.H {
		h := &helpers.H{Name: name}
		h.Send = func(req helpers.M, _ time.Duration) (helpers.M, error) {
			reqs = append(reqs, req)
			switch req["method"] {
			case "Runtime.evaluate":
				return helpers.M{"result": helpers.M{"result": helpers.M{"value": "Example"}}}, nil
			case "Target.closeTarget":
				return nil, errors.New("No target with given id found (CDP -32602)")
			}
			return helpers.M{"result": helpers.M{}}, nil
		}
		return h
	}
	return &reqs
}

func TestEvalActions(t *testing.T) {
	reqs := fakeDaemon(t)
	var out bytes.Buffer
	_, err := Eval(`
click_at_xy(10, 20, {button: "right"});
print(js("document.title"), {a: [1, 2]});
try { close_tab("nope"); } catch (e) { print("caught:", e.message); }
`, nil, &out)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "Example {\"a\":[1,2]}\ncaught: No target with given id found (CDP -32602)\n" {
		t.Fatalf("output %q", got)
	}
	click := (*reqs)[0]["params"].(helpers.M)
	if click["x"] != 10.0 || click["button"] != "right" {
		t.Fatalf("click %v", click)
	}
}

func TestUncaughtErrorHasLocation(t *testing.T) {
	fakeDaemon(t)
	_, err := Eval("\n\nnot_a_helper()", nil, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "not_a_helper is not defined") || !strings.Contains(err.Error(), "eval.js:3") {
		t.Fatal(err)
	}
}

func TestEvalReturnsLastExpression(t *testing.T) {
	fakeDaemon(t)
	v, err := Eval("({n: cfg.n + 1})", map[string]any{"cfg": map[string]any{"n": 1}}, &bytes.Buffer{})
	if err != nil || v.(map[string]any)["n"] != int64(2) {
		t.Fatal(v, err)
	}
}

func TestOptionsVersusPositional(t *testing.T) {
	cases := []struct {
		js         string
		positional int
		want       string
	}{
		{`f("n", {title: "t"})`, 2, "n|t"},
		{`f({name: "n", title: "t"})`, 2, "n|t"},
		{`f("n", "t")`, 2, "n|t"},
		{`f({targetId: "T"})`, 2, "T|"},
		{`f("x", {targetId: "T"})`, 1, "x|"},
		{`f({target_id: "T"})`, 2, "T|"},
	}
	for _, c := range cases {
		r := newRunner(&bytes.Buffer{})
		var got string
		r.bind("f", c.positional, func(a args) (any, error) {
			got = a.str(0, "name", "") + "|" + a.str(1, "title", "")
			return nil, nil
		})
		if _, err := r.rt.RunString(c.js); err != nil || got != c.want {
			t.Errorf("%s: %q %v", c.js, got, err)
		}
	}
}

// A caught failure leaves the agent tab unprepared, so the next helper tries again.
func TestFailedTabSetupRetries(t *testing.T) {
	reqs := fakeDaemon(t)
	t.Setenv("BH_AGENT_ID", "review")
	tabs := 0
	inner := newHelpers
	newHelpers = func(name string) *helpers.H {
		h := inner(name)
		send := h.Send
		h.Send = func(req helpers.M, d time.Duration) (helpers.M, error) {
			if req["meta"] == "agent_tab" {
				if tabs++; tabs == 1 {
					return nil, errors.New("daemon died")
				}
				return helpers.M{}, nil
			}
			return send(req, d)
		}
		return h
	}
	var out bytes.Buffer
	if _, err := Eval(`try { js("1"); } catch (e) { print("caught"); } print(js("document.title")); js("2");`, nil, &out); err != nil {
		t.Fatal(err)
	}
	if tabs != 2 || !strings.Contains(out.String(), "caught") {
		t.Fatalf("tabs=%d out=%q reqs=%d", tabs, out.String(), len(*reqs))
	}
}

func TestCanceledScriptStopsSendingKeyEvents(t *testing.T) {
	t.Setenv("BH_AGENT_ID", "none")
	t.Setenv("BH_AGENT_WORKSPACE", t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	original := newHelpers
	t.Cleanup(func() { newHelpers = original })
	requests := 0
	newHelpers = func(name string) *helpers.H {
		return &helpers.H{Name: name, Send: func(req helpers.M, _ time.Duration) (helpers.M, error) {
			if req["method"] == "Input.dispatchKeyEvent" {
				requests++
				cancel()
			}
			return helpers.M{"result": helpers.M{}}, nil
		}}
	}
	_, err := RunScript(ctx, `press_key("a"); press_key("b")`, nil, io.Discard, nil, nil)
	if err == nil || requests != 1 {
		t.Fatalf("requests=%d, error=%v", requests, err)
	}
}
