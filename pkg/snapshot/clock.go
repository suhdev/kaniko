/*
Copyright 2026 Google LLC

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package snapshot

import (
	"os"
	"syscall"
	"time"

	"github.com/sirupsen/logrus"
)

const (
	clockWaitLimit = 3 * time.Second
	nanosPerSecond = int64(time.Second)
)

// waitForTimestampTick blocks until a file written now in dir would get a
// ctime later than newest (in nanoseconds).
//
// Filesystems store timestamps with a granularity that can be coarser than
// the time between two writes (the kernel uses a clock that only advances
// every few milliseconds, and some filesystems store whole seconds). Without
// this wait, a file could be recorded by a scan and then modified again
// within the same clock tick, keeping identical timestamps, and the change
// would be missed. If newest has no sub-second part the filesystem is
// assumed to store whole seconds, and the wait extends to the next second.
func waitForTimestampTick(newest int64, dir string) {
	if newest <= 0 {
		return
	}
	target := newest
	if newest%nanosPerSecond == 0 {
		target = newest + nanosPerSecond - 1
	}
	f, err := os.CreateTemp(dir, ".kaniko-clock-")
	if err != nil {
		logrus.Debugf("Cannot create clock probe in %s, falling back to sleeping: %v", dir, err)
		waitWallClock(target)
		return
	}
	defer os.Remove(f.Name())
	defer f.Close()

	deadline := time.Now().Add(clockWaitLimit)
	sleep := 500 * time.Microsecond
	for {
		if _, err := f.Write([]byte{0}); err != nil {
			waitWallClock(target)
			return
		}
		var st syscall.Stat_t
		if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
			waitWallClock(target)
			return
		}
		if st.Ctim.Nano() > target {
			return
		}
		if time.Now().After(deadline) {
			logrus.Warnf("Filesystem clock did not advance within %s; snapshots may miss changes made in the same instant", clockWaitLimit)
			return
		}
		time.Sleep(sleep)
		sleep = min(2*sleep, 50*time.Millisecond)
	}
}

func waitWallClock(target int64) {
	if d := time.Until(time.Unix(0, target)); d > 0 {
		time.Sleep(min(d+10*time.Millisecond, clockWaitLimit))
	} else {
		time.Sleep(10 * time.Millisecond)
	}
}
