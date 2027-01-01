package main

// Register connector factories only. Instances are created from explicit configuration.
import (
	_ "github.com/alibaba/cc-stand/platform/gmail"
	_ "github.com/alibaba/cc-stand/platform/larkcli"
	_ "github.com/alibaba/cc-stand/platform/slackcli"
)
