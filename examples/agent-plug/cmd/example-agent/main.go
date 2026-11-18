// Command example-agent is the fixture agent program the reference plug
// connects. It keeps chats in a store under its home, runs one turn from its
// command line, and calls the plug's tools from its hooks:
//
//	example-agent --home H open <chat> <title>   open a chat; hook oa_chat_start
//	example-agent --home H say <chat> <text>     the person types; hook oa_messages_person_turn
//	example-agent --home H close <chat>          close a chat; hook oa_chat_end
//	example-agent --home H resume <chat> <text>  run the woken turn in a closed chat
//	example-agent --home H queue <inbox> <text>  hand an open chat a turn
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	example "github.com/openabstractions/abstractions/examples/agent-plug"
)

func main() {
	home := flag.String("home", ".", "the program's home folder")
	flag.Parse()
	if err := run(context.Background(), *home, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "example-agent:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, home string, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: open|say|close|resume|queue <chat> [text]")
	}
	store := example.Store{Home: home}
	verb, chat, text := args[0], args[1], ""
	if len(args) > 2 {
		text = args[2]
	}
	title := func() string {
		chats, _ := store.Read()
		return chats[chat].Title
	}
	turn := func(line string) error {
		return store.Update(func(chats map[string]example.Chat) {
			c := chats[chat]
			c.Turns = append(c.Turns, line)
			chats[chat] = c
		})
	}
	switch verb {
	case "open":
		if err := store.Update(func(chats map[string]example.Chat) { chats[chat] = example.Chat{Title: text} }); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(home, "running"), nil, 0o600); err != nil {
			return err
		}
		return example.Hook(ctx, home, example.ToolChatStart, chat, text)
	case "say":
		if err := turn("person: " + text); err != nil {
			return err
		}
		return example.Hook(ctx, home, example.ToolPersonTurn, chat, title())
	case "close":
		_ = os.Remove(filepath.Join(home, "running"))
		return example.Hook(ctx, home, example.ToolChatEnd, chat, title())
	case "resume":
		if err := turn("woken: " + text); err != nil {
			return err
		}
		return example.WokenTurn(ctx, home, chat, title(), text)
	case "queue":
		f, err := os.OpenFile(filepath.Join(home, "queue"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = fmt.Fprintf(f, "%s %s\n", chat, text)
		return err
	}
	return fmt.Errorf("unknown verb %q", verb)
}
