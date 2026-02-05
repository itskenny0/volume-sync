//go:build windows

package main

import (
	"log"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
)

var (
	moduser32              = syscall.NewLazyDLL("user32.dll")
	procSendInput          = moduser32.NewProc("SendInput")
	procGetMessageExtraInfo = moduser32.NewProc("GetMessageExtraInfo")
)

const (
	INPUT_KEYBOARD    = 1
	KEYEVENTF_KEYUP   = 0x0002
	VK_VOLUME_UP      = 0xAF
	VK_VOLUME_DOWN    = 0xAE
	VK_VOLUME_MUTE    = 0xAD
)

// KEYBDINPUT structure
type KEYBDINPUT struct {
	Vk        uint16
	Scan      uint16
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

// INPUT structure
type INPUT struct {
	Type uint32
	Ki   KEYBDINPUT
	_    [8]byte // Padding for union
}

// Windows Core Audio GUIDs
var (
	CLSID_MMDeviceEnumerator = ole.NewGUID("{BCDE0395-E52F-467C-8E3D-C4579291692E}")
	IID_IMMDeviceEnumerator  = ole.NewGUID("{A95664D2-9614-4F35-A746-DE8DB63617E6}")
	IID_IAudioEndpointVolume = ole.NewGUID("{5CDF2C82-841E-4546-9722-0CF74078229A}")
)

const (
	eRender         = 0
	eMultimedia     = 1
	DEVICE_STATE_ACTIVE = 0x00000001
)

// VolumeController manages Windows audio volume
type VolumeController struct {
	mmde             *ole.IUnknown
	endpoint         *ole.IUnknown
	audioEndpointVol *ole.IDispatch

	onVolumeChange func(volume int)

	// For debouncing local changes
	lastBroadcast time.Time
	mu            sync.Mutex

	// To prevent feedback loops
	ignoreNextChange bool
	ignoreMu         sync.Mutex
}

// NewVolumeController creates a new volume controller
func NewVolumeController(onVolumeChange func(volume int)) (*VolumeController, error) {
	ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED)

	vc := &VolumeController{
		onVolumeChange: onVolumeChange,
	}

	if err := vc.initAudio(); err != nil {
		return nil, err
	}

	return vc, nil
}

func (vc *VolumeController) initAudio() error {
	// Create MMDeviceEnumerator
	unknown, err := ole.CreateInstance(CLSID_MMDeviceEnumerator, IID_IMMDeviceEnumerator)
	if err != nil {
		return err
	}
	vc.mmde = unknown

	// Get default audio endpoint
	mmdeVtbl := (*iMMDeviceEnumeratorVtbl)(unsafe.Pointer(unknown.RawVTable))

	var endpoint *ole.IUnknown
	hr, _, _ := syscall.SyscallN(
		mmdeVtbl.GetDefaultAudioEndpoint,
		uintptr(unsafe.Pointer(unknown)),
		uintptr(eRender),
		uintptr(eMultimedia),
		uintptr(unsafe.Pointer(&endpoint)),
	)
	if hr != 0 {
		return ole.NewError(hr)
	}
	vc.endpoint = endpoint

	// Activate IAudioEndpointVolume
	deviceVtbl := (*iMMDeviceVtbl)(unsafe.Pointer(endpoint.RawVTable))

	var audioEndpointVol *ole.IDispatch
	hr, _, _ = syscall.SyscallN(
		deviceVtbl.Activate,
		uintptr(unsafe.Pointer(endpoint)),
		uintptr(unsafe.Pointer(IID_IAudioEndpointVolume)),
		uintptr(0x17), // CLSCTX_ALL
		uintptr(0),
		uintptr(unsafe.Pointer(&audioEndpointVol)),
	)
	if hr != 0 {
		return ole.NewError(hr)
	}
	vc.audioEndpointVol = audioEndpointVol

	return nil
}

// iMMDeviceEnumeratorVtbl is the vtable for IMMDeviceEnumerator
type iMMDeviceEnumeratorVtbl struct {
	QueryInterface         uintptr
	AddRef                 uintptr
	Release                uintptr
	EnumAudioEndpoints     uintptr
	GetDefaultAudioEndpoint uintptr
	GetDevice              uintptr
	RegisterEndpointNotificationCallback uintptr
	UnregisterEndpointNotificationCallback uintptr
}

// iMMDeviceVtbl is the vtable for IMMDevice
type iMMDeviceVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	Activate       uintptr
	OpenPropertyStore uintptr
	GetId          uintptr
	GetState       uintptr
}

// iAudioEndpointVolumeVtbl is the vtable for IAudioEndpointVolume
type iAudioEndpointVolumeVtbl struct {
	QueryInterface                        uintptr
	AddRef                                uintptr
	Release                               uintptr
	RegisterControlChangeNotify           uintptr
	UnregisterControlChangeNotify         uintptr
	GetChannelCount                       uintptr
	SetMasterVolumeLevel                  uintptr
	SetMasterVolumeLevelScalar            uintptr
	GetMasterVolumeLevel                  uintptr
	GetMasterVolumeLevelScalar            uintptr
	SetChannelVolumeLevel                 uintptr
	SetChannelVolumeLevelScalar           uintptr
	GetChannelVolumeLevel                 uintptr
	GetChannelVolumeLevelScalar           uintptr
	SetMute                               uintptr
	GetMute                               uintptr
	GetVolumeStepInfo                     uintptr
	VolumeStepUp                          uintptr
	VolumeStepDown                        uintptr
	QueryHardwareSupport                  uintptr
	GetVolumeRange                        uintptr
}

// GetVolume returns current volume as 0-100
func (vc *VolumeController) GetVolume() int {
	if vc.audioEndpointVol == nil {
		return -1
	}

	vtbl := (*iAudioEndpointVolumeVtbl)(unsafe.Pointer(vc.audioEndpointVol.RawVTable))

	var level float32
	hr, _, _ := syscall.SyscallN(
		vtbl.GetMasterVolumeLevelScalar,
		uintptr(unsafe.Pointer(vc.audioEndpointVol)),
		uintptr(unsafe.Pointer(&level)),
	)
	if hr != 0 {
		return -1
	}

	return int(level * 100)
}

// SetVolume sets volume using simulated keypresses to show HUD
func (vc *VolumeController) SetVolume(targetVolume int) {
	log.Printf("SetVolume called with target=%d%%", targetVolume)

	vc.ignoreMu.Lock()
	vc.ignoreNextChange = true
	vc.ignoreMu.Unlock()

	currentVolume := vc.GetVolume()
	log.Printf("Current volume: %d%%, target: %d%%", currentVolume, targetVolume)

	if currentVolume < 0 || currentVolume == targetVolume {
		log.Printf("No change needed")
		return
	}

	// Calculate steps needed (each keypress = ~2% volume change)
	diff := targetVolume - currentVolume

	var vk uint16
	var direction string
	if diff > 0 {
		vk = VK_VOLUME_UP
		direction = "UP"
	} else {
		vk = VK_VOLUME_DOWN
		direction = "DOWN"
		diff = -diff
	}

	// Send keypresses to reach target volume
	// Each keypress changes volume by 2%, so we need diff/2 keypresses
	steps := (diff + 1) / 2
	if steps == 0 && diff > 0 {
		steps = 1
	}

	log.Printf("Sending %d %s keypresses", steps, direction)

	for i := 0; i < steps; i++ {
		sendKeyPress(vk)
		time.Sleep(10 * time.Millisecond)
	}

	// Reset ignore flag after a short delay
	go func() {
		time.Sleep(200 * time.Millisecond)
		vc.ignoreMu.Lock()
		vc.ignoreNextChange = false
		vc.ignoreMu.Unlock()
	}()
}

func sendKeyPress(vk uint16) {
	extraInfo, _, _ := procGetMessageExtraInfo.Call()

	inputs := []INPUT{
		{
			Type: INPUT_KEYBOARD,
			Ki: KEYBDINPUT{
				Vk:        vk,
				Flags:     0,
				ExtraInfo: extraInfo,
			},
		},
		{
			Type: INPUT_KEYBOARD,
			Ki: KEYBDINPUT{
				Vk:        vk,
				Flags:     KEYEVENTF_KEYUP,
				ExtraInfo: extraInfo,
			},
		},
	}

	procSendInput.Call(
		uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])),
		uintptr(unsafe.Sizeof(inputs[0])),
	)
}

// StartMonitoring polls for volume changes (simplified approach)
func (vc *VolumeController) StartMonitoring() {
	// Lock OS thread for COM
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	log.Printf("Starting volume monitoring")
	lastVolume := vc.GetVolume()
	log.Printf("Initial volume: %d%%", lastVolume)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for range ticker.C {
		currentVolume := vc.GetVolume()
		if currentVolume < 0 {
			continue
		}

		if currentVolume != lastVolume {
			log.Printf("Volume changed: %d%% -> %d%%", lastVolume, currentVolume)
			lastVolume = currentVolume

			// Check if we should ignore this change (it came from us)
			vc.ignoreMu.Lock()
			shouldIgnore := vc.ignoreNextChange
			vc.ignoreMu.Unlock()

			if shouldIgnore {
				log.Printf("Ignoring self-triggered change")
				continue
			}

			// Debounce: don't broadcast too frequently
			vc.mu.Lock()
			if time.Since(vc.lastBroadcast) > 100*time.Millisecond {
				vc.lastBroadcast = time.Now()
				if vc.onVolumeChange != nil {
					log.Printf("Triggering broadcast for volume %d%%", currentVolume)
					go vc.onVolumeChange(currentVolume)
				}
			} else {
				log.Printf("Debounced")
			}
			vc.mu.Unlock()
		}
	}
}

// Close releases resources
func (vc *VolumeController) Close() {
	if vc.audioEndpointVol != nil {
		vc.audioEndpointVol.Release()
	}
	if vc.endpoint != nil {
		vc.endpoint.Release()
	}
	if vc.mmde != nil {
		vc.mmde.Release()
	}
	ole.CoUninitialize()
}
