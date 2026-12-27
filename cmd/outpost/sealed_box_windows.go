package main

import "errors"

func sealedBecome(string) error { return errors.New("this needs Linux") }
