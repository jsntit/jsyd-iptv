//go:build windows

package main

import "context"

func watchReloadSignal(ctx context.Context, onReload func()) {}
