package main

// The single engine + infoengine live in the internal package (internal.Eng /
// internal.Info) so every layer — executor, feature handlers, infoengine — shares
// ONE connection pool, concurrency bucket and cache. Do NOT create a second
// singleton here: two engines double the per-account concurrency (spurring CA
// "concurrent sessions" 429s) and split the catalogue cache.

import (
	// Register the three cores (their init() calls core.Register).
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/codearts"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
)
