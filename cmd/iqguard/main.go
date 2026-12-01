package main

import (
	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/combined"
)

func main() { p := combined.New(); defer p.Close(); pluginv1.Serve(p) }
