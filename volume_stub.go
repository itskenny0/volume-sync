//go:build !windows

package main

import "errors"

// VolumeController stub for non-Windows platforms
type VolumeController struct{}

func NewVolumeController(onVolumeChange func(volume int)) (*VolumeController, error) {
	return nil, errors.New("volume control only supported on Windows")
}

func (vc *VolumeController) GetVolume() int {
	return -1
}

func (vc *VolumeController) SetVolume(volume int) {}

func (vc *VolumeController) StartMonitoring() {}

func (vc *VolumeController) Close() {}
