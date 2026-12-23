//go:build windows

package heavyslot

import "context"

const supported = false

func collect(context.Context, string, int, string, bool) (*Slots, error) { return &Slots{}, nil }

// CurrentUsage reports that slots are not available on Windows.
func CurrentUsage() (Usage, bool) { return Usage{}, false }
