// Package mcp calls the tools of a Model Context Protocol (MCP) server as
// ALAN effects, so an author.ToolLoop can use tools that already exist as MCP
// servers.
//
// The client speaks the stdio transport without an SDK: newline-delimited
// JSON-RPC to a server process it starts. It is dual-era, as the 2026-07-28
// revision's backward-compatibility rules describe: it probes with
// server/discover and uses the stateless revision when the server supports
// it, and otherwise falls back to the initialize handshake of 2025-11-25 and
// earlier.
//
// Typical use: start a Client once to list the server's tools, Declare the
// ones the program may use, put their declarations in author.ToolLoopOptions,
// and register New(Config{Server, Tools}) under the tools' capability at run
// time. The adapter starts its own server process on first use.
//
// An MCP tool is ordinary trusted deployment code from ALAN's point of view,
// and its effects are external. The adapter therefore never resends a call,
// and it reports an outcome as known only when the protocol says the request
// was not processed or the deployer has said so (Tool.KnownErrors). See
// Adapter.Execute for each case and docs/mcp.md for the guide.
package mcp
