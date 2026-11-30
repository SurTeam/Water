package goui

import (
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const (
	notificationTargetKey             = "water_target"
	notificationDefaultActionIdent    = "com.apple.UNNotificationDefaultActionIdentifier"
)

var notificationFramework struct {
	sync.Once
	ready bool
}

var notificationDelegate struct {
	sync.Once
	instance objc.ID
	err      error
}

var activeNotificationPlatform atomic.Pointer[macNativePlatform]

type notificationBlockLayout struct {
	isa      uintptr
	flags    int32
	reserved int32
	invoke   uintptr
}

func ensureNotificationFramework() bool {
	notificationFramework.Do(func() {
		_, err := purego.Dlopen("/System/Library/Frameworks/UserNotifications.framework/UserNotifications", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		notificationFramework.ready = err == nil
	})
	return notificationFramework.ready
}

func callNotificationCompletion(completion objc.ID, args ...uintptr) {
	if completion == 0 {
		return
	}
	blockPointer := *(*unsafe.Pointer)(unsafe.Pointer(&completion))
	block := (*notificationBlockLayout)(blockPointer)
	callArgs := make([]uintptr, 0, 1+len(args))
	callArgs = append(callArgs, uintptr(completion))
	callArgs = append(callArgs, args...)
	purego.SyscallN(block.invoke, callArgs...)
}

func handleNotificationResponse(response objc.ID) {
	if response == 0 {
		return
	}
	actionID := macString(macSend(response, "actionIdentifier"))
	if actionID != notificationDefaultActionIdent {
		return
	}
	notification := macSend(response, "notification")
	if notification == 0 {
		return
	}
	request := macSend(notification, "request")
	if request == 0 {
		return
	}
	content := macSend(request, "content")
	if content == 0 {
		return
	}
	raw := ""
	if userInfo := macSend(content, "userInfo"); userInfo != 0 {
		value := macSend(userInfo, "objectForKey:", macText(notificationTargetKey))
		if value != 0 && macSend(value, "isKindOfClass:", macClass("NSString")) != 0 {
			raw = macString(value)
		}
	}
	if p := activeNotificationPlatform.Load(); p != nil && p.emit != nil {
		p.emit("notification-click:" + raw)
	}
}

func registerNotificationDelegate() (objc.ID, error) {
	notificationDelegate.Do(func() {
		protocol := objc.GetProtocol("UNUserNotificationCenterDelegate")
		if protocol == nil {
			notificationDelegate.err = fmt.Errorf("UNUserNotificationCenterDelegate unavailable")
			return
		}
		class, err := objc.RegisterClass("WaterNotificationDelegate", objc.GetClass("NSObject"), []*objc.Protocol{protocol}, nil, []objc.MethodDef{{
			Cmd: objc.RegisterName("userNotificationCenter:willPresentNotification:withCompletionHandler:"),
			Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID, _ objc.ID, completion objc.ID) {
				const presentationOptions = uintptr((1 << 1) | (1 << 2) | (1 << 3) | (1 << 4))
				callNotificationCompletion(completion, presentationOptions)
			},
		}, {
			Cmd: objc.RegisterName("userNotificationCenter:didReceiveNotificationResponse:withCompletionHandler:"),
			Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID, response objc.ID, completion objc.ID) {
				defer callNotificationCompletion(completion)
				defer macAutoreleasePool()()
				handleNotificationResponse(response)
			},
		}})
		if err != nil {
			notificationDelegate.err = err
			return
		}
		notificationDelegate.instance = macSend(objc.ID(class), "new")
	})
	return notificationDelegate.instance, notificationDelegate.err
}

func installNotificationDelegate(center objc.ID, p *macNativePlatform) bool {
	instance, err := registerNotificationDelegate()
	if err != nil || instance == 0 {
		p.setNotificationStatus("delegate_unavailable")
		return false
	}
	activeNotificationPlatform.Store(p)
	macSend(center, "setDelegate:", instance)
	return true
}

func (p *macNativePlatform) ensureNotificationDelegate() {
	bundle := macSend(macClass("NSBundle"), "mainBundle")
	if macSend(bundle, "bundleIdentifier") == 0 {
		return
	}
	if !ensureNotificationFramework() {
		return
	}
	center := macSend(macClass("UNUserNotificationCenter"), "currentNotificationCenter")
	installNotificationDelegate(center, p)
}

// UNUserNotificationCenter requires an app bundle identifier.
func (p *macNativePlatform) Notify(title, body string, target notificationTarget) {
	var payload string
	if target != (notificationTarget{}) {
		if encoded, err := json.Marshal(target); err == nil {
			payload = string(encoded)
		}
	}
	p.onMain(func() {
		bundle := macSend(macClass("NSBundle"), "mainBundle")
		if macSend(bundle, "bundleIdentifier") == 0 {
			p.setNotificationStatus("app_bundle_required")
			return
		}
		if !ensureNotificationFramework() {
			p.setNotificationStatus("framework_unavailable")
			return
		}
		center := macSend(macClass("UNUserNotificationCenter"), "currentNotificationCenter")
		if !installNotificationDelegate(center, p) {
			return
		}
		completion := objc.NewBlock(func(_ objc.Block, granted bool, err objc.ID) {
			if err != 0 {
				p.setNotificationStatus("authorization_failed: " + macString(macSend(err, "localizedDescription")))
				return
			}
			if !granted {
				p.setNotificationStatus("permission_denied")
				return
			}
			p.onMain(func() {
				content := macSend(macClass("UNMutableNotificationContent"), "new")
				defer macSend(content, "release")
				macSend(content, "setTitle:", macText(title))
				macSend(content, "setBody:", macText(body))
				if payload != "" {
					userInfo := macSend(macClass("NSDictionary"), "dictionaryWithObject:forKey:", macText(payload), macText(notificationTargetKey))
					macSend(content, "setUserInfo:", userInfo)
				}
				identifier := macSend(macSend(macClass("NSUUID"), "UUID"), "UUIDString")
				request := macSend(macClass("UNNotificationRequest"), "requestWithIdentifier:content:trigger:", identifier, content, objc.ID(0))
				delivered := objc.NewBlock(func(_ objc.Block, err objc.ID) {
					if err != 0 {
						p.setNotificationStatus("delivery_failed: " + macString(macSend(err, "localizedDescription")))
					} else {
						p.setNotificationStatus("scheduled")
					}
				})
				macSend(center, "addNotificationRequest:withCompletionHandler:", request, delivered)
				delivered.Release()
			})
		})
		macSend(center, "requestAuthorizationWithOptions:completionHandler:", uintptr(1|2|4), completion)
		completion.Release()
	})
}

func (p *macNativePlatform) setNotificationStatus(status string) { p.notificationStatus.Store(&status) }
