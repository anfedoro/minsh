//go:build windows

package winservice

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type Runtime func(context.Context) error

const (
	serviceAllAccess       = 0xF01FF
	serviceWin32OwnProcess = 0x10
	serviceAutoStart       = 0x2
	serviceErrorNormal     = 0x1
	serviceControlStop     = 0x1
	serviceRunning         = 0x4
	serviceStopped         = 0x1
	serviceStartPending    = 0x2
	serviceStopPending     = 0x3
	serviceSpecificError   = 1066
)

var advapi32 = syscall.NewLazyDLL("advapi32.dll")
var (
	openSCManager      = advapi32.NewProc("OpenSCManagerW")
	openService        = advapi32.NewProc("OpenServiceW")
	deleteService      = advapi32.NewProc("DeleteService")
	startService       = advapi32.NewProc("StartServiceW")
	controlService     = advapi32.NewProc("ControlService")
	closeServiceHandle = advapi32.NewProc("CloseServiceHandle")
	registerDispatcher = advapi32.NewProc("StartServiceCtrlDispatcherW")
	registerHandler    = advapi32.NewProc("RegisterServiceCtrlHandlerExW")
	setStatus          = advapi32.NewProc("SetServiceStatus")
)

func utf16(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }
func handle(name string, access uintptr) (syscall.Handle, error) {
	h, _, e := openSCManager.Call(0, 0, windows.SC_MANAGER_CONNECT)
	if h == 0 {
		return 0, e
	}
	svc, _, e := openService.Call(h, uintptr(unsafe.Pointer(utf16(name))), access)
	closeServiceHandle.Call(h)
	if svc == 0 {
		return 0, e
	}
	return syscall.Handle(svc), nil
}
func DomainController() bool {
	const verNTDomainController = 2
	return windows.RtlGetVersion().ProductType == verNTDomainController
}

func Install(c Config) error {
	if c.Name == "" || c.Executable == "" {
		return errors.New("service name and executable are required")
	}
	account, err := serviceAccount(c, DomainController())
	if err != nil {
		return err
	}
	identity, err := windows.UTF16PtrFromString(account)
	if err != nil {
		return err
	}
	exe, err := filepath.Abs(c.Executable)
	if err != nil {
		return err
	}
	cfg, err := filepath.Abs(c.ConfigPath)
	if err != nil {
		return err
	}
	state, err := filepath.Abs(c.StateDir)
	if err != nil {
		return err
	}
	mgr, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CREATE_SERVICE)
	if err != nil {
		return err
	}
	defer windows.CloseServiceHandle(mgr)
	bin := fmt.Sprintf("\"%s\" --service --config %s --state-dir %s", exe, quote(cfg), quote(state))
	// Both virtual and managed identities require a NULL password. A NULL
	// identity would silently select LocalSystem, so never retry without it.
	svc, err := windows.CreateService(mgr, utf16(c.Name), utf16(value(c.DisplayName, c.Name)),
		windows.SERVICE_QUERY_STATUS, serviceWin32OwnProcess, serviceAutoStart, serviceErrorNormal,
		utf16(bin), nil, nil, nil, identity, nil)
	if err != nil {
		return fmt.Errorf("create service with the selected account: %w", err)
	}
	return windows.CloseServiceHandle(svc)
}
func quote(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\n\v\"") {
		return s
	}
	var out strings.Builder
	out.WriteByte('"')
	backslashes := 0
	for _, r := range s {
		if r == '\\' {
			backslashes++
			continue
		}
		if r == '"' {
			out.WriteString(strings.Repeat(`\`, backslashes*2+1))
			out.WriteRune(r)
			backslashes = 0
			continue
		}
		out.WriteString(strings.Repeat(`\`, backslashes))
		backslashes = 0
		out.WriteRune(r)
	}
	out.WriteString(strings.Repeat(`\`, backslashes*2))
	out.WriteByte('"')
	return out.String()
}
func value(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
func Uninstall(name string) error {
	svc, e := handle(name, serviceAllAccess)
	if e != nil {
		return e
	}
	defer closeServiceHandle.Call(uintptr(svc))
	r, _, e := deleteService.Call(uintptr(svc))
	if r == 0 {
		return e
	}
	return nil
}
func Start(name string) error {
	svc, e := handle(name, serviceAllAccess)
	if e != nil {
		return e
	}
	defer closeServiceHandle.Call(uintptr(svc))
	r, _, e := startService.Call(uintptr(svc), 0, 0)
	if r == 0 {
		return e
	}
	return nil
}
func Stop(name string) error {
	svc, e := handle(name, serviceAllAccess)
	if e != nil {
		return e
	}
	defer closeServiceHandle.Call(uintptr(svc))
	var st serviceStatus
	r, _, e := controlService.Call(uintptr(svc), serviceControlStop, uintptr(unsafe.Pointer(&st)))
	if r == 0 {
		return e
	}
	return nil
}

type serviceStatus struct{ ServiceType, CurrentState, ControlsAccepted, Win32ExitCode, ServiceSpecificExitCode, CheckPoint, WaitHint uint32 }

func Query(name string) (string, int, error) {
	svc, e := handle(name, windows.SERVICE_QUERY_STATUS)
	if e != nil {
		return "", 0, e
	}
	defer closeServiceHandle.Call(uintptr(svc))
	var st windows.SERVICE_STATUS_PROCESS
	var needed uint32
	if err := windows.QueryServiceStatusEx(windows.Handle(svc), windows.SC_STATUS_PROCESS_INFO, (*byte)(unsafe.Pointer(&st)), uint32(unsafe.Sizeof(st)), &needed); err != nil {
		return "", 0, err
	}
	switch st.CurrentState {
	case serviceRunning:
		return "running", int(st.ProcessId), nil
	case serviceStopped:
		return "stopped", 0, nil
	case serviceStartPending:
		return "start_pending", 0, nil
	case serviceStopPending:
		return "stop_pending", 0, nil
	}
	return "unknown", 0, nil
}
func Run(c Config, runtime Runtime) error {
	if runtime == nil {
		return errors.New("service runtime callback is required")
	}
	if c.Name == "" {
		return errors.New("service name is required")
	}
	runtimeErr := make(chan error, 1)
	mainProc := syscall.NewCallback(func(_ uint32, _ **uint16) uintptr {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		statusHandle, _, err := registerHandler.Call(uintptr(unsafe.Pointer(utf16(c.Name))), syscall.NewCallback(func(control uint32, _ uint32, _ uintptr, _ uintptr) uintptr {
			if control == serviceControlStop {
				cancel()
				return 0
			}
			return 0
		}), 0)
		if statusHandle == 0 {
			runtimeErr <- errors.New("RegisterServiceCtrlHandlerEx failed")
			return 1
		}
		setServiceStatus(statusHandle, serviceStartPending)
		setServiceStatus(statusHandle, serviceRunning)
		err = runtime(ctx)
		if err != nil {
			runtimeErr <- err
			setServiceStatusCode(statusHandle, serviceStopped, serviceSpecificError, 1)
			return 1
		}
		setServiceStatus(statusHandle, serviceStopped)
		return 0
	})
	table := []serviceTable{{name: utf(c.Name), proc: mainProc}, {}}
	r, _, err := registerDispatcher.Call(uintptr(unsafe.Pointer(&table[0])))
	if r == 0 {
		return err
	}
	select {
	case err := <-runtimeErr:
		return err
	default:
		return nil
	}
}
func setServiceStatus(h uintptr, state uint32) {
	setServiceStatusCode(h, state, 0, 0)
}
func setServiceStatusCode(h uintptr, state, exitCode, specificExitCode uint32) {
	st := serviceStatus{ServiceType: serviceWin32OwnProcess, CurrentState: state, ControlsAccepted: 0, Win32ExitCode: exitCode, ServiceSpecificExitCode: specificExitCode, WaitHint: 0}
	if state == serviceRunning {
		st.ControlsAccepted = serviceControlStop
	}
	_, _, _ = setStatus.Call(h, uintptr(unsafe.Pointer(&st)))
}

type serviceTable struct {
	name *uint16
	proc uintptr
}

func utf(s string) *uint16 { return utf16(s) }
