package clockoligit

import (
	"fmt"
	"os"
	"runtime"
	"time"
)

func (w wizard) progress(label string) func(error) {
	start := time.Now()
	file, ok := w.output.(*os.File)
	var stop, joined chan struct{}
	if ok && runtime.GOOS != "windows" && os.Getenv("TERM") != "dumb" {
		if info, err := file.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			stop, joined = make(chan struct{}), make(chan struct{})
		}
	}
	if stop == nil {
		fmt.Fprintf(w.output, "%s...\n", label)
	} else {
		fmt.Fprintf(w.output, "\r%s... |", label)
		go func() {
			defer close(joined)
			ticker := time.NewTicker(120 * time.Millisecond)
			defer ticker.Stop()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				case <-ticker.C:
					fmt.Fprintf(w.output, "\r%s... %c", label, "|/-\\"[i%4])
				}
			}
		}()
	}
	return func(err error) {
		if stop != nil {
			close(stop)
			<-joined
			fmt.Fprint(w.output, "\r")
		}
		result := "done"
		if err != nil {
			result = "failed"
		}
		fmt.Fprintf(w.output, "%s — %s (%s)\n", label, result, time.Since(start).Round(time.Millisecond))
	}
}
