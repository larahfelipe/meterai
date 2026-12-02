//go:build !windows

package main

// reportFatal adds nothing off Windows, where stderr reaches the user.
func reportFatal(error) {}
