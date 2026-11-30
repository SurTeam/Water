package goui

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/ebitengine/purego/objc"
	"github.com/google/uuid"
)

var testNotificationStubs struct {
	sync.Once
	responseClass objc.Class
	notifClass    objc.Class
	requestClass  objc.Class
	contentClass  objc.Class
	err           error
	actionID      string
	userInfo      objc.ID
}

func registerNotificationTestClasses(t *testing.T) {
	t.Helper()
	testNotificationStubs.Do(func() {
		testNotificationStubs.contentClass, testNotificationStubs.err = objc.RegisterClass(
			"WaterTestNotificationContent",
			objc.GetClass("NSObject"),
			nil,
			nil,
			[]objc.MethodDef{{
				Cmd: objc.RegisterName("userInfo"),
				Fn: func(_ objc.ID, _ objc.SEL) objc.ID {
					return testNotificationStubs.userInfo
				},
			}},
		)
		if testNotificationStubs.err != nil {
			return
		}
		testNotificationStubs.requestClass, testNotificationStubs.err = objc.RegisterClass(
			"WaterTestNotificationRequest",
			objc.GetClass("NSObject"),
			nil,
			nil,
			[]objc.MethodDef{{
				Cmd: objc.RegisterName("content"),
				Fn: func(_ objc.ID, _ objc.SEL) objc.ID {
					return macSend(macSend(objc.ID(testNotificationStubs.contentClass), "new"), "autorelease")
				},
			}},
		)
		if testNotificationStubs.err != nil {
			return
		}
		testNotificationStubs.notifClass, testNotificationStubs.err = objc.RegisterClass(
			"WaterTestNotification",
			objc.GetClass("NSObject"),
			nil,
			nil,
			[]objc.MethodDef{{
				Cmd: objc.RegisterName("request"),
				Fn: func(_ objc.ID, _ objc.SEL) objc.ID {
					return macSend(macSend(objc.ID(testNotificationStubs.requestClass), "new"), "autorelease")
				},
			}},
		)
		if testNotificationStubs.err != nil {
			return
		}
		testNotificationStubs.responseClass, testNotificationStubs.err = objc.RegisterClass(
			"WaterTestNotificationResponse",
			objc.GetClass("NSObject"),
			nil,
			nil,
			[]objc.MethodDef{{
				Cmd: objc.RegisterName("actionIdentifier"),
				Fn: func(_ objc.ID, _ objc.SEL) objc.ID {
					return macText(testNotificationStubs.actionID)
				},
			}, {
				Cmd: objc.RegisterName("notification"),
				Fn: func(_ objc.ID, _ objc.SEL) objc.ID {
					return macSend(macSend(objc.ID(testNotificationStubs.notifClass), "new"), "autorelease")
				},
			}},
		)
	})
	if testNotificationStubs.err != nil {
		t.Fatal(testNotificationStubs.err)
	}
}

func TestMacNotificationDelegateHandlesClickAndDismiss(t *testing.T) {
	if !ensureNotificationFramework() {
		t.Skip("UserNotifications.framework unavailable")
	}
	delegate, err := registerNotificationDelegate()
	if err != nil || delegate == 0 {
		t.Fatalf("registerNotificationDelegate: %v", err)
	}
	for _, selector := range []string{
		"userNotificationCenter:willPresentNotification:withCompletionHandler:",
		"userNotificationCenter:didReceiveNotificationResponse:withCompletionHandler:",
	} {
		if macSend(delegate, "respondsToSelector:", objc.RegisterName(selector)) == 0 {
			t.Fatalf("delegate does not respond to %s", selector)
		}
	}

	registerNotificationTestClasses(t)
	defer macAutoreleasePool()()

	var emitted []string
	platform := &macNativePlatform{emit: func(action string) {
		emitted = append(emitted, action)
	}}
	prev := activeNotificationPlatform.Swap(platform)
	t.Cleanup(func() { activeNotificationPlatform.Store(prev) })

	target := notificationTarget{
		Connection: uuid.New(),
		Workspace:  uuid.New(),
		Tab:        uuid.New(),
		Pane:       uuid.New(),
	}
	payload, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	testNotificationStubs.userInfo = macSend(
		macClass("NSDictionary"),
		"dictionaryWithObject:forKey:",
		macText(string(payload)),
		macText(notificationTargetKey),
	)
	testNotificationStubs.actionID = notificationDefaultActionIdent

	response := macSend(objc.ID(testNotificationStubs.responseClass), "new")
	defer macSend(response, "release")

	completed := false
	block := objc.NewBlock(func(_ objc.Block) {
		completed = true
	})
	defer block.Release()

	macSend(
		delegate,
		"userNotificationCenter:didReceiveNotificationResponse:withCompletionHandler:",
		objc.ID(0),
		response,
		block,
	)
	if !completed {
		t.Fatal("completion handler was not invoked for notification click")
	}
	wantAction := "notification-click:" + string(payload)
	if len(emitted) != 1 || emitted[0] != wantAction {
		t.Fatalf("emitted=%v want [%q]", emitted, wantAction)
	}

	// Dismissing the notification must still call completion, without waking/focusing.
	emitted = nil
	completed = false
	testNotificationStubs.actionID = "com.apple.UNNotificationDismissActionIdentifier"
	macSend(
		delegate,
		"userNotificationCenter:didReceiveNotificationResponse:withCompletionHandler:",
		objc.ID(0),
		response,
		block,
	)
	if !completed {
		t.Fatal("completion handler was not invoked for notification dismiss")
	}
	if len(emitted) != 0 {
		t.Fatalf("dismissal should not emit click action, got %v", emitted)
	}
}
