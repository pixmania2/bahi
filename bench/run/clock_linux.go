package main

import "golang.org/x/sys/unix"

func readClocks() (clocks, error) {
	var c clocks
	for _, x := range []struct {
		id int32
		to *int64
	}{{unix.CLOCK_MONOTONIC_RAW, &c.raw}, {unix.CLOCK_MONOTONIC, &c.mono}, {unix.CLOCK_REALTIME, &c.wall}} {
		var ts unix.Timespec
		if err := unix.ClockGettime(x.id, &ts); err != nil {
			return clocks{}, err
		}
		*x.to = ts.Nano()
	}
	return c, nil
}
