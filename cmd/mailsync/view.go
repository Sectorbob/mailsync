package main

import (
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Sectorbob/mailsync/internal/pass"
	"github.com/Sectorbob/mailsync/internal/view"
)

// runView: mailsync -config FILE view plan|once|run, a unified inbox (internal/view).
func runView(config string, args []string) {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: mailsync [-config FILE] view plan|once|run")
		os.Exit(2)
	}
	c, err := view.Load(config)
	if err != nil {
		log.Fatal(err)
	}
	switch args[0] {
	case "plan":
		res, err := view.Run(c, true)
		fmt.Println(res)
		if err != nil {
			log.Fatal(err)
		}
	case "once":
		keepLogs(c.DataDir)
		res, err := view.Run(c, false)
		log.Print(res)
		if err != nil {
			log.Fatal(err)
		}
	case "run":
		keepLogs(c.DataDir)
		every, _ := time.ParseDuration(c.Interval)
		log.Printf("mailsync %s: view %q, every %s", version, c.View, every)
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
		failing, last := 0, ""
		for {
			res, err := view.Run(c, false)
			// one line per pass that changed something or failed; a quiet pass logs nothing
			switch line := res.String(); {
			case err != nil:
				log.Printf("pass: %v", err)
			case line != last || res.Added+res.Dropped+res.Moved+res.Kept > 0:
				log.Print(line)
			}
			if err == nil {
				last = res.String()
			}
			switch {
			case err != nil && !pass.Notified(err):
				// a pass a minute: alert after 10 minutes failing
				if failing++; failing == 10 {
					pass.Notify(c.Alerts(), "mailsync failing", fmt.Sprintf("%d passes in a row failed: %v", failing, err))
				}
			case err == nil && !res.BreakerTripped:
				failing = 0
				if pass.Alerted() {
					if serr := pass.Send(c.Alerts(), "mailsync working again", res.String(), "default"); serr != nil {
						log.Printf("ntfy: %v", serr)
					}
					pass.Clear()
				}
			}
			select {
			case <-stop:
				log.Print("stopping")
				return
			case <-time.After(every):
			}
		}
	default:
		fmt.Fprintln(os.Stderr, "usage: mailsync [-config FILE] view plan|once|run")
		os.Exit(2)
	}
}
