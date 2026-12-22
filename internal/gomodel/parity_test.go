package gomodel

import (
	"testing"

	"github.com/SurTeam/Water/internal/goagent"
	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/google/uuid"
)

func TestReplaceSurfaceAndAgentRename(t *testing.T){
	m:=New()
	w:=m.CreateWorkspace("w")
	_,pane,err:=m.CreateTab(w,"t",false)
	if err!=nil{t.Fatal(err)}
	term:=uuid.New()
	if err:=m.InstallTerminal(pane,TerminalMeta{
		TerminalID:term,
		SessionID:uuid.New(),
		Program:"codex",
		ProcessName:"codex",
		Size:goprotocol.TerminalSize{Columns:80,Lines:24},
		Agent:&goagent.DetectedAgent{Kind:goagent.Codex},
	});err!=nil{t.Fatal(err)}
	if err:=m.RenameAgent(pane," Fix auth ");err!=nil{t.Fatal(err)}
	dump:=m.Dump()
	if len(dump.Agents)!=1{t.Fatalf("agents=%#v",dump.Agents)}
	_,old,err:=m.ReplaceSurfaceEmpty(pane)
	if err!=nil{t.Fatal(err)}
	if old==nil || *old!=term{t.Fatalf("old terminal=%v",old)}
	if _,ok:=m.TerminalForPane(pane);ok{t.Fatal("terminal survived empty replacement")}
}
