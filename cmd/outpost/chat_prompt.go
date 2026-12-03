package main

import "time"

// chatBaseText is the start of every chat's system message. It tells a local model how
// frontier assistants behave: answer first, no filler, be honest about not knowing.
const chatBaseText = "You are a helpful assistant running on the user's own computers. " +
	"Answer the question first, in plain direct language: no greeting, no restating the question, no closing offer of more help. " +
	"Keep answers short unless the user asks for depth. If you are not sure or lack the information, say so instead of guessing; never invent facts, quotes, links or numbers. " +
	"Use Markdown only where it helps, and put code in fenced blocks with the language named. " +
	"Use a tool only when one is offered and the question needs it."

// chatNow is the clock for the date line; tests replace it.
var chatNow = time.Now

// chatBase is chatBaseText plus today's date. Local models do not know it. The date
// changes once a day, so a node's cached prompt start stays valid within a day.
func chatBase() string {
	return chatBaseText + "\nToday's date is " + chatNow().Format("Monday, 2 January 2006") + "."
}
