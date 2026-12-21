package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Sectorbob/mailsync/internal/home"
	"github.com/Sectorbob/mailsync/internal/pass"
)

const homeUsage = `usage: mailsync [-config FILE] home plan|once|run|check
       mailsync [-config FILE] home test -folder F [-script FILE|-] [-n N]`

// runHome: the home service (internal/home): filters on new mail, then the unified inbox.
func runHome(config string, args []string) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, homeUsage)
		os.Exit(2)
	}
	c, err := home.Load(config)
	if err != nil {
		log.Fatal(err)
	}
	switch args[0] {
	case "check": // the config and every script load
		fmt.Printf("%s: ok (%d filters", config, len(c.Filters))
		if c.View != nil {
			fmt.Printf(", view %q", c.View.Folder)
		}
		fmt.Println(")")
	case "test":
		fs := flag.NewFlagSet("test", flag.ExitOnError)
		folder := fs.String("folder", "", "the folder whose messages to try the rules on")
		script := fs.String("script", "", "another script to try (- for standard input); default: the folder's filter")
		n := fs.Int("n", 200, "how many of the newest messages")
		fs.Parse(args[1:])
		if *folder == "" {
			fmt.Fprintln(os.Stderr, homeUsage)
			os.Exit(2)
		}
		if err := home.Test(c, *folder, *script, *n); err != nil {
			log.Fatal(err)
		}
	case "plan":
		res, err := home.Run(c, true)
		fmt.Println(res)
		if err != nil {
			log.Fatal(err)
		}
	case "once":
		keepLogs(c.DataDir)
		res, err := home.Run(c, false)
		log.Print(res)
		if err != nil {
			log.Fatal(err)
		}
	case "run":
		keepLogs(c.DataDir)
		every, _ := time.ParseDuration(c.Interval)
		log.Printf("mailsync %s: home, %d filters, view %v, every %s", version, len(c.Filters), c.View != nil, every)
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
		failing, last := 0, ""
		for {
			res, err := home.Run(c, false)
			// a line per pass that changed something or failed; quiet passes log nothing
			switch line := res.String(); {
			case err != nil:
				log.Printf("pass: %v", err)
			case line != last || res.Changed():
				log.Print(line)
			}
			if err == nil {
				last = res.String()
			}
			switch {
			case err != nil && !pass.Notified(err):
				// a pass a minute: alert after 10 failing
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
		fmt.Fprintln(os.Stderr, homeUsage)
		os.Exit(2)
	}
}
