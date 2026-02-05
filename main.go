package main

import (
	"log"
	"os"
	"path/filepath"
	"runtime"

	"github.com/getlantern/systray"
	"github.com/google/uuid"
)

var (
	instanceID string
	network    *Network
	volume     *VolumeController
)

func main() {
	// Only run on Windows
	if runtime.GOOS != "windows" {
		log.Fatal("This program only runs on Windows")
	}

	// Set up logging to file next to executable
	exePath, _ := os.Executable()
	logPath := filepath.Join(filepath.Dir(exePath), "volume-sync.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err == nil {
		log.SetOutput(logFile)
		log.SetFlags(log.Ltime | log.Lmicroseconds)
	}

	// Generate unique instance ID
	instanceID = uuid.New().String()
	log.Printf("Starting Volume Sync, instance ID: %s", instanceID)

	log.Printf("Initializing systray...")

	// Start systray (this blocks until quit)
	systray.Run(onReady, onExit)
}

func onReady() {
	log.Printf("onReady called - setting up systray")

	// Set up systray
	systray.SetIcon(Icon)
	systray.SetTitle("Volume Sync")
	systray.SetTooltip("Volume Sync - Synchronizing volume across network")

	log.Printf("Systray icon set, adding menu...")

	mQuit := systray.AddMenuItem("Exit", "Exit Volume Sync")

	// Handle quit
	go func() {
		<-mQuit.ClickedCh
		systray.Quit()
	}()

	// Initialize volume controller
	var err error
	volume, err = NewVolumeController(func(vol int) {
		// Local volume changed - broadcast to network
		log.Printf("LOCAL VOLUME CHANGE DETECTED: %d%%", vol)
		if network != nil {
			network.BroadcastVolume(vol)
		}
	})
	if err != nil {
		log.Printf("Failed to initialize volume controller: %v", err)
		return
	}
	log.Printf("Volume controller initialized, current volume: %d%%", volume.GetVolume())

	// Initialize network
	network, err = NewNetwork(instanceID, func(vol int) {
		// Received volume from network - apply locally
		log.Printf("NETWORK VOLUME RECEIVED: %d%%, applying locally", vol)
		if volume != nil {
			volume.SetVolume(vol)
		}
	})
	if err != nil {
		log.Printf("Failed to initialize network: %v", err)
		return
	}
	log.Printf("Network initialized")

	// Start background tasks
	log.Printf("Starting background tasks...")
	go volume.StartMonitoring()
	go network.StartReceiving()
	go network.StartHeartbeat(func() int {
		if volume != nil {
			return volume.GetVolume()
		}
		return -1
	})
}

func onExit() {
	// Cleanup
	if network != nil {
		network.Close()
	}
	if volume != nil {
		volume.Close()
	}
}
