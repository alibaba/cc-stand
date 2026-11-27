package main

import (
	"os"
)

func validateOutboundStdin(data []byte) error {
	if os.Getenv("CC_STAND_ALLOW_LOSSY_STDIN") == "1" {
		return nil
	}
	printable := 0
	questionMarks := 0
	for _, b := range data {
		if b > 0x7f {
			return nil
		}
		if b >= 0x20 && b <= 0x7e {
			printable++
			if b == '?' {
				questionMarks++
			}
		}
	}
	if questionMarks >= 4 && questionMarks*4 >= printable {
		return errLossyOutboundStdin
	}
	return nil
}
