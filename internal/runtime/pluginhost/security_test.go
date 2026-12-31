package pluginhost

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/config"
	p "RaiseMyFish/internal/core/plugin"
	"RaiseMyFish/internal/skills"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockLLM struct{}

func (mockLLM) Complete(_ context.Context, id, prompt string) (string, error) {
	return id + ":" + prompt, nil
}
func TestProcessBoundary(t *testing.T) {
	t.Setenv("SYNTHETIC_PRIVATE_VALUE", "test")
	root := t.TempDir()
	script := filepath.Join(root, "test.cjs")
	code := `const {args,callback:c}=JSON.parse(require('fs').readFileSync(0,'utf8'))
 if(process.env.SYNTHETIC_PRIVATE_VALUE || process.env.PATH || !process.cwd().endsWith('data')) process.exit(2)
 async function send(op,token=c.token){
 const r=await fetch(c.url,{method:'POST',headers:{Authorization:'Bearer '+token},body:JSON.stringify({op,key:'k',value:42,prompt:'ok'})})
 return r.status===200?await r.text():String(r.status)
 }
 async function main(){
 if(args==='large') return console.log('x'.repeat(262145))
 if(args==='double') return console.log('{}\n{}')
 if(args==='timeout') return setTimeout(()=>{},5000)
 const text=[await send(args,'bad'),await send(args),await send(args)].join('|')
 console.log(JSON.stringify({text}))
 }
 main()`
	if err := os.WriteFile(script, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	s := SubprocessRuntime{root: root, script: script, kv: inmem.NewPluginStore(), llm: mockLLM{}, m: base("probe", "", "owner")}
	s.m.Entry = "test.cjs"
	for _, item := range []struct{ capability, arg, want string }{{"kv", "put", "403|{}\n|403"}, {"kv", "llm", "403|403|403"}, {"llm_proxy", "llm", "403|{\"text\":\"probe:ok\"}\n|403"}, {"llm_proxy", "get", "403|403|403"}} {
		s.m.Permission.Capabilities = []string{item.capability}
		res, err := s.Invoke(t.Context(), p.Request{Args: item.arg})
		if err != nil || res.Text != item.want {
			t.Fatalf("%q %v", res.Text, err)
		}
	}
	if _, ok, err := s.kv.Get(t.Context(), "probe", "k"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	s.m.TimeoutSeconds = 1
	for _, arg := range []string{"large", "double", "timeout"} {
		if _, err := s.Invoke(t.Context(), p.Request{Args: arg}); err == nil {
			t.Fatal(arg)
		}
	}
	for _, name := range []string{script, "../test.cjs", "data/../test.cjs", "C:/escape"} {
		if _, err := confined(root, name); err == nil {
			t.Fatal(name)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "escape")); err == nil {
		if _, err := confined(root, "escape"); err == nil {
			t.Fatal("链接逃逸")
		}
	}
}
func TestLifecycle(t *testing.T) {
	ticks := make(chan context.Context, 4)
	schedule := func(ctx context.Context, _, _ string) { ticks <- ctx; <-ctx.Done() }
	m := base("multi", "", "owner")
	m.Commands = []p.CommandSpec{{Name: "/calc secret", Aliases: []string{"/calc other"}}}
	m.Schedules = []p.ScheduleSpec{{Cron: "@every 1s"}}
	m.Permission.Capabilities = []string{"cron"}
	r, err := NewRegistry(Options{Config: config.Plugins{Enabled: true, Dir: t.TempDir()}, OnSchedule: schedule, Builtins: []p.Plugin{builtin{m, calculate}}, Embed: func(context.Context, []string) ([][]float32, error) { return nil, errors.New("offline") }})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	a := p.Access{Channel: "qq", Scope: "private", Role: "anyone"}
	if _, ok := r.Match(a, "/calc other 2"); ok {
		t.Fatal("权限回退")
	}
	a.Role = "owner"
	if hit, ok := r.Match(a, "/calc other 2"); !ok || hit.ID != "multi" || hit.Args != "2" {
		t.Fatal(hit)
	}
	poke := base("poke", "", "owner")
	poke.EventOnly = true
	if err := r.Register(builtin{poke, calculate}); err != nil {
		t.Fatal(err)
	}
	q := p.Request{Access: a, Args: "42"}
	if _, err := r.Invoke(t.Context(), "poke", q); err == nil {
		t.Fatal("事件越权")
	}
	if _, err := r.InvokeEvent(t.Context(), "poke", q); err != nil {
		t.Fatal(err)
	}
	for _, v := range r.List() {
		if v.ID == "calc" && len(v.Prototypes.Hints) == 0 {
			t.Fatal("降级")
		}
		v.Permission.AllowedChannels[0] = "other"
	}
	select {
	case ctx := <-ticks:
		if err := r.Disable("multi"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
			t.Fatal("未取消")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("未调度")
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for range 20 {
				r.Snapshot()
				r.Match(a, "/calc 2")
				r.Help(a)
			}
		})
	}
	for range 5 {
		if err := r.Reload("calc"); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	r.Close()
	if len(r.List()) != 0 || r.Enable("calc") == nil {
		t.Fatal("关闭")
	}
}
func TestSkill(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "guide")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("---\nname: guide\ndescription: help\nversion: 1\n---\nhello"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := skills.New(skills.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRegistry(Options{Skills: s, Config: config.Plugins{Enabled: true, Dir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	a := p.Access{Channel: "qq", Scope: "private", Role: "owner"}
	v, err := r.Invoke(t.Context(), "guide", p.Request{Access: a})
	if err != nil || !strings.Contains(v.Text, "hello") {
		t.Fatal(err)
	}
}
