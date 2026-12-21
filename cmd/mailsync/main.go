// mailsync keeps a provider's mailbox (Proton, through Proton Mail Bridge) and its copy on a
// home mail server (Stalwart) in step, both ways, by the provider's own message IDs: a move on
// either side is a move on the other, and nothing is ever uploaded to the provider.
//
//	mailsync [-config FILE] plan              one pass that writes nothing: what it would do
//	mailsync [-config FILE] once [-mode M]    one pass (mode from the config unless -mode)
//	mailsync [-config FILE] run               a pass every interval, until stopped
//	mailsync [-config FILE] approve N         let the next pass make up to N provider changes
//	mailsync [-config FILE] undo -since D [-dry]   reverse provider changes made in the last D
//	mailsync [-config FILE] journal [-since D]     list provider changes made
//	mailsync [-config FILE] notify-test       send a test alert to the ntfy topic
//	mailsync [-config FILE] view plan|once|run   a unified inbox (internal/view): its own config
//	mailsync version
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Sectorbob/mailsync/internal/pass"
	"github.com/Sectorbob/mailsync/internal/store"
)

var version = "dev"

// failAfter failed passes in a row (without an alert of their own) send one alert.
const failAfter = 3

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	config := flag.String("config", "/config/mailsync.json", "configuration file")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: mailsync [-config FILE] plan|once|run|approve N|undo -since D|journal|notify-test|view plan|once|run|version")
	}
	flag.Parse()
	if flag.NArg() < 1 {
		flag.Usage()
		os.Exit(2)
	}
	cmd, args := flag.Arg(0), flag.Args()[1:]
	if cmd == "version" {
		fmt.Println("mailsync", version)
		return
	}
	if cmd == "view" {
		runView(*config, args)
		return
	}
	c, err := pass.Load(*config)
	if err != nil {
		log.Fatal(err)
	}
	if cmd == "run" || cmd == "once" {
		keepLogs(c.DataDir)
	}

	switch cmd {
	case "plan":
		res, err := pass.Run(c, pass.Plan, true)
		fmt.Println(res)
		if err != nil {
			log.Fatal(err)
		}
	case "once":
		fs := flag.NewFlagSet("once", flag.ExitOnError)
		mode := fs.String("mode", string(c.Mode), "plan, pull or full")
		fs.Parse(args)
		res, err := pass.Run(c, pass.Mode(*mode), false)
		log.Print(res)
		if err != nil {
			log.Fatal(err)
		}
	case "run":
		every, _ := time.ParseDuration(c.Interval)
		log.Printf("mailsync %s: mode %s, every %s", version, c.Mode, every)
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
		failing := 0 // passes in a row that failed without an alert of their own
		for {
			res, err := pass.Run(c, c.Mode, false)
			if err != nil {
				log.Printf("pass: %v", err)
			} else {
				log.Print(res)
			}
			switch {
			case err != nil && !pass.Notified(err):
				// Bridge or Stalwart down, a login refused: alert once it has lasted a while
				if failing++; failing == failAfter {
					pass.Notify(c, "mailsync failing", fmt.Sprintf("%d passes in a row failed (%s): %v", failing, time.Duration(failing)*every, err))
				}
			case err == nil && !res.BreakerTripped:
				failing = 0
				if pass.Alerted() {
					if serr := pass.Send(c, "mailsync working again", res.String(), "default"); serr != nil {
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
	case "notify-test":
		if c.Ntfy == nil || c.Ntfy.URL == "" {
			log.Fatal("no ntfy topic in the config")
		}
		if err := pass.Send(c, "mailsync: test", "A test alert from mailsync "+version+": alerts reach you.", "default"); err != nil {
			log.Fatal(err)
		}
		fmt.Println("sent: check your phone")
	case "approve":
		if len(args) != 1 {
			log.Fatal("approve N: the number of provider changes to allow in the next pass")
		}
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 1 {
			log.Fatalf("approve %q: a number", args[0])
		}
		if err := store.Approve(c.DataDir, n); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("the next pass may make up to %d provider changes\n", n)
	case "undo":
		fs := flag.NewFlagSet("undo", flag.ExitOnError)
		since := fs.Duration("since", 0, "undo provider changes made in this last stretch of time (e.g. 2h)")
		dry := fs.Bool("dry", false, "only print what would be undone")
		fs.Parse(args)
		if *since <= 0 {
			log.Fatal("undo needs -since, e.g. -since 2h")
		}
		if err := pass.Undo(c, time.Now().Add(-*since), *dry); err != nil {
			log.Fatal(err)
		}
	case "journal":
		fs := flag.NewFlagSet("journal", flag.ExitOnError)
		since := fs.Duration("since", 7*24*time.Hour, "how far back")
		fs.Parse(args)
		entries, err := store.ReadJournal(c.DataDir, time.Now().Add(-*since))
		if err != nil {
			log.Fatal(err)
		}
		for _, e := range entries {
			undo := ""
			if e.Undo {
				undo = " (undo)"
			}
			a := e.Action
			fmt.Printf("%s %-14s %s %s -> %s +%v -%v: %s%s\n", e.Time.Format(time.RFC3339), a.Kind, a.ID, a.From, a.To, a.Add, a.Del, e.Result, undo)
		}
	default:
		flag.Usage()
		os.Exit(2)
	}
}
