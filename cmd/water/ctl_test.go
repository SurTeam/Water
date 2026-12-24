package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goclient"
	"github.com/SurTeam/Water/internal/goserver"
	"github.com/google/uuid"
)

func withCLIServer(t *testing.T, fn func(socket string)) {
	t.Helper()
	socket:=filepath.Join("/tmp","water-go-cli-"+uuid.New().String()+".sock")
	srv:=goserver.New(socket)
	done:=make(chan error,1)
	go func(){done<-srv.ListenAndServe()}()
	defer func(){
		_ = srv.Close()
		select{
		case err:=<-done:
			if err!=nil{t.Fatalf("server shutdown: %v",err)}
		case <-time.After(time.Second):
			t.Fatal("server did not stop")
		}
	}()

	client:=goclient.New(socket)
	deadline:=time.Now().Add(2*time.Second)
	for{
		var pong any
		if err:=client.Call("ping",map[string]any{},&pong);err==nil{break}
		if time.Now().After(deadline){t.Fatal("server did not become ready")}
		time.Sleep(10*time.Millisecond)
	}
	fn(socket)
}

func TestExistingScenarioFixturesThroughGoCLI(t *testing.T){
	fixtures:=[]string{"workspace_basic.json","terminal_basic.json"}
	for _,fixture:=range fixtures{
		t.Run(fixture,func(t *testing.T){
			withCLIServer(t,func(socket string){
				path:=filepath.Join("..","..","tests","scenarios",fixture)
				if err:=run([]string{"--socket",socket,"scenario","run",path});err!=nil{
					t.Fatalf("scenario %s: %v",fixture,err)
				}
			})
		})
	}
}

func TestEventTypeNameParity(t *testing.T){
	cases:=map[string]string{
		"agent_started":"agent.started",
		"terminal_output_changed":"terminal.output_changed",
		"workspace_created":"workspace.created",
	}
	for wire,want:=range cases{
		if got:=eventTypeName(wire);got!=want{
			t.Fatalf("%q => %q, want %q",wire,got,want)
		}
	}
}


func TestPlatformScenarioFixturesThroughGoCLI(t *testing.T){
	cases:=[]struct{
		name string
		required string
	}{
		{name:"terminal_zsh.json",required:"/opt/homebrew/bin/zsh"},
		{name:"agent_detection.json",required:"/bin/zsh"},
	}
	for _,tc:=range cases{
		t.Run(tc.name,func(t *testing.T){
			if _,err:=os.Stat(tc.required);err!=nil{t.Skipf("%s is unavailable: %v",tc.required,err)}
			withCLIServer(t,func(socket string){
				path:=filepath.Join("..","..","tests","scenarios",tc.name)
				if err:=run([]string{"--socket",socket,"scenario","run",path});err!=nil{
					t.Fatalf("scenario %s: %v",tc.name,err)
				}
			})
		})
	}
}


func TestControlInvocationAllowsGlobalFlagsBeforeCommand(t *testing.T){
	tests:=[]struct{
		args []string
		want bool
	}{
		{[]string{"ping"},true},
		{[]string{"agent","list"},true},
		{[]string{"--socket","/tmp/water.sock","ping"},true},
		{[]string{"--socket","/tmp/water.sock","agent","list"},true},
		{[]string{"--control-socket=/tmp/water.sock","scenario","run","fixture.json"},true},
		{[]string{"--config","/tmp/water.json","ctl","state"},true},
		{[]string{"--config","/tmp/water.json","agent","export"},true},
		{[]string{"--socket","/tmp/water.sock"},false},
		{[]string{"--ssh","host"},false},
		{[]string{"tui"},false},
		{[]string{"--help"},false},
		{nil,false},
	}
	for _,tc:=range tests{
		if got:=isControlInvocation(tc.args);got!=tc.want{
			t.Fatalf("isControlInvocation(%q)=%v want %v",tc.args,got,tc.want)
		}
	}
}

func TestIsControlArgumentCoversAllControlSubcommands(t *testing.T) {
	controlArgs := []string{
		"ctl", "state", "info", "version", "--version", "-V", "client",
		"connections", "connection", "sockets", "socket", "ui", "server", "debug",
		"workspace", "tab", "pane", "surface", "terminal", "agent", "worktree", "operation", "scenario", "ping",
	}
	for _, arg := range controlArgs {
		if !isControlArgument(arg) {
			t.Errorf("isControlArgument(%q) = false, want true", arg)
		}
	}
	nonControlArgs := []string{"", "tui", "mcp", "--ssh", "--socket", "--control-socket", "--config", "--help", "-h", "unknown"}
	for _, arg := range nonControlArgs {
		if isControlArgument(arg) {
			t.Errorf("isControlArgument(%q) = true, want false", arg)
		}
	}
}

func TestUsageTextCoversControlSurface(t *testing.T) {
	usage := usageText()
	required := []string{
		"--socket|--control-socket",
		"--config",
		"water ctl ping",
		"water ctl client",
		"water ctl connections list",
		"socket",
		"water ctl debug memory",
		"water ctl debug metrics",
		"water ctl server info",
		"water ctl server shutdown",
		"water ctl server web status|start|stop|pair|devices",
		"water ctl server web configure",
		"water ctl server web cancel",
		"water ctl server web revoke",
		"water ctl ui state",
		"snapshot",
		"water ctl ui drag",
		"water ctl ui menu",
		"water ctl tab move-to-workspace",
		"water ctl pane promote-to-tab",
		"water ctl pane content",
		"--row",
		"--column",
		"--columns",
		"water ctl surface replace --empty",
		"water ctl terminal attach",
		"water ctl agent list",
		"water ctl agent export",
		"water ctl agent configure",
		"water ctl agent test",
		"PowerShell",
		"JOB_KILL",
	}
	for _, token := range required {
		if !strings.Contains(usage, token) {
			t.Errorf("usageText() missing %q", token)
		}
	}
}
