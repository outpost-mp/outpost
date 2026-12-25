package platform

import "time"

// PowerEvery is how often ReadPower may be asked.
const PowerEvery = 5 * time.Second

// ReadPower reads the battery and the heat of this machine. It only reads a few small files.
func ReadPower() Power { return linuxPower("/") }
