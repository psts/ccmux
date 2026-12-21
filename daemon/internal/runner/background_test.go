package runner

import "testing"

func TestBackgroundWork(t *testing.T) {
	r := refreshRig(t)
	sess, err := r.sup.Create(NewSession{Cwd: "/r/app"})
	if err != nil {
		t.Fatal(err)
	}
	r.reconcile()
	if works, err := r.sup.BackgroundWork(sess.ID); works || err != nil {
		t.Fatalf("nothing running = %v, %v", works, err)
	}
	r.run[sess.ID].snap = map[string]any{"info": map[string]any{"tasks": []any{map[string]any{"id": "t1", "type": "local_bash"}}}}
	if works, err := r.sup.BackgroundWork(sess.ID); !works || err != nil {
		t.Fatalf("a command running = %v, %v", works, err)
	}
	r.run[sess.ID].srv.Close()
	if works, err := r.sup.BackgroundWork(sess.ID); works || err == nil {
		t.Fatalf("a runner that is gone = %v, %v; want an error", works, err)
	}
}
