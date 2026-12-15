// rodpoc: capture every script a page runs (inline, eval, workers, OOPIF, service worker)
// using browser-level Target.setAutoAttach (flatten) + Debugger.getScriptSource per session.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"

	"jsmin/spike/record/fixture"
)

func main() {
	chrome := flag.String("chrome", `C:\Program Files\Google\Chrome\Application\chrome.exe`, "")
	proxy := flag.String("proxy", "", "e.g. 127.0.0.1:8080 (Burp)")
	headed := flag.Bool("headed", false, "")
	wait := flag.Duration("wait", 4*time.Second, "")
	flag.Parse()

	url, stop, err := fixture.Start()
	if err != nil {
		panic(err)
	}
	defer stop()

	dir, _ := os.MkdirTemp("", "jsmin-rod-")
	defer os.RemoveAll(dir)
	l := launcher.New().Bin(*chrome).Headless(!*headed).Leakless(false).UserDataDir(dir)
	if *proxy != "" {
		// <-loopback> forces localhost through the proxy too (Chrome bypasses it by default).
		l = l.Proxy(*proxy).Set("proxy-bypass-list", "<-loopback>").Set("ignore-certificate-errors")
	}
	// rod disables site isolation by default; a real browser has it on, so test with it on.
	l = l.Delete("disable-features").Delete("disable-site-isolation-trials")
	// A person drives `record`: no automation banner, navigator.webdriver stays false.
	l = l.Delete("enable-automation")
	defer l.Kill()
	b := rod.New().ControlURL(l.MustLaunch()).MustConnect()
	if os.Getenv("SPIKE_DEBUG") != "" {
		fmt.Println("flags:", l.FormatArgs())
	}

	var (
		mu       sync.Mutex
		found    = map[string][]string{}
		types    = map[proto.TargetSessionID]string{}
		seen     = map[proto.TargetTargetID]bool{}
		scripts  int
		srcErrs  []string
		requests []string
		pageSess = make(chan proto.TargetSessionID, 1)
		wg       sync.WaitGroup
	)

	setup := func(s proto.TargetSessionID, typ string) {
		p := b.PageFromSession(s)
		dbg := func(step string, err error) {
			if err != nil && os.Getenv("SPIKE_DEBUG") != "" {
				fmt.Printf("  setup %s %s: %v\n", typ, step, err)
			}
		}
		if os.Getenv("SPIKE_DEBUG") != "" {
			fmt.Printf("  setup %s start\n", typ)
			defer fmt.Printf("  setup %s done\n", typ)
		}
		_, err := proto.DebuggerEnable{}.Call(p)
		dbg("Debugger.enable", err)
		dbg("Network.enable", proto.NetworkEnable{}.Call(p)) // fails on some worker types; not fatal
		dbg("Target.setAutoAttach", proto.TargetSetAutoAttach{AutoAttach: true, WaitForDebuggerOnStart: true, Flatten: true}.Call(p))
		dbg("Runtime.runIfWaitingForDebugger", proto.RuntimeRunIfWaitingForDebugger{}.Call(p))
		if typ == "page" {
			select {
			case pageSess <- s:
			default:
			}
		}
	}

	events := b.Event()
	go func() {
		for msg := range events {
			switch msg.Method {
			case "Target.attachedToTarget":
				var e proto.TargetAttachedToTarget
				msg.Load(&e)
				mu.Lock()
				types[e.SessionID] = string(e.TargetInfo.Type)
				dup := seen[e.TargetInfo.TargetID]
				seen[e.TargetInfo.TargetID] = true
				mu.Unlock()
				if dup {
					// Same target reached via browser- and page-level auto-attach: let it run, capture once.
					go proto.RuntimeRunIfWaitingForDebugger{}.Call(b.PageFromSession(e.SessionID))
					continue
				}
				if os.Getenv("SPIKE_DEBUG") != "" {
					fmt.Printf("attach %-15s waiting=%v %s\n", e.TargetInfo.Type, e.WaitingForDebugger, e.TargetInfo.URL)
				}
				go setup(e.SessionID, string(e.TargetInfo.Type))
			case "Debugger.scriptParsed":
				var e proto.DebuggerScriptParsed
				msg.Load(&e)
				s := msg.SessionID
				if os.Getenv("SPIKE_DEBUG") != "" {
					mu.Lock()
					fmt.Printf("  parsed [%s] %s\n", types[s], e.URL)
					mu.Unlock()
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					res, err := proto.DebuggerGetScriptSource{ScriptID: e.ScriptID}.Call(b.PageFromSession(s))
					mu.Lock()
					defer mu.Unlock()
					scripts++
					if err != nil {
						srcErrs = append(srcErrs, fmt.Sprintf("%s %s: %v", types[s], e.URL, err))
						return
					}
					for _, m := range fixture.Markers {
						if strings.Contains(res.ScriptSource, m) {
							found[m] = appendUniq(found[m], types[s])
						}
					}
				}()
			case "Network.requestWillBeSent":
				var e proto.NetworkRequestWillBeSent
				msg.Load(&e)
				if strings.Contains(e.Request.URL, "/api/") {
					mu.Lock()
					requests = append(requests, e.Request.Method+" "+e.Request.URL)
					mu.Unlock()
				}
			}
		}
	}()

	// Browser-level auto-attach: pages, service workers; each page then auto-attaches its own children.
	if err := (proto.TargetSetAutoAttach{AutoAttach: true, WaitForDebuggerOnStart: true, Flatten: true}).Call(b); err != nil {
		panic(err)
	}
	var ps proto.TargetSessionID
	select {
	case ps = <-pageSess:
	case <-time.After(5 * time.Second):
		// No page existed to auto-attach: open one ourselves.
		proto.TargetCreateTarget{URL: "about:blank"}.Call(b)
		ps = <-pageSess
	}
	// In real `record` the person navigates; the spike navigates for them.
	if _, err := (proto.PageNavigate{URL: url}).Call(b.PageFromSession(ps)); err != nil {
		panic(err)
	}
	time.Sleep(*wait)
	wg.Wait()
	if r, err := (proto.RuntimeEvaluate{Expression: "String(navigator.webdriver)", ReturnByValue: true}).Call(b.PageFromSession(ps)); err == nil {
		fmt.Println("  navigator.webdriver =", r.Result.Value.String())
	} else {
		fmt.Println("  navigator.webdriver: evaluate error:", err)
	}

	mu.Lock()
	defer mu.Unlock()
	missing := fixture.Report(fmt.Sprintf("rod proxy=%q scripts=%d", *proxy, scripts), found)
	fmt.Println("  requests:", requests)
	if len(srcErrs) > 0 {
		fmt.Println("  getScriptSource errors:", srcErrs)
	}
	if missing > 0 {
		os.Exit(1)
	}
}

func appendUniq(xs []string, x string) []string {
	for _, v := range xs {
		if v == x {
			return xs
		}
	}
	return append(xs, x)
}
