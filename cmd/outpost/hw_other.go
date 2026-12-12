//go:build !windows

package main

//lint:ignore U1000 the field of this type (statSampler.win) is only read on Windows
type winStats struct{}

func windowsCPU(*CPUInfo)                       {}
func windowsGPUs() []GPUInfo                    { return []GPUInfo{} }
func windowsIntegratedGPUs() []GPUInfo          { return []GPUInfo{} }
func (s *statSampler) sampleWindows(*Heartbeat) {}
