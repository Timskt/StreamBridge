package config

import (
	"fmt"

	"streambridge/internal/srtout"
)

func ValidateSRT(outputs []SRTOutput) error {
	seen := make(map[string]bool, len(outputs))
	for i, output := range outputs {
		if output.Filter != "" && !safeSIPToken.MatchString(output.Filter) {
			return fmt.Errorf("SRT output %d has an invalid filter id", i+1)
		}
		if err := srtout.ValidateURL(output.URL); err != nil {
			return fmt.Errorf("SRT output %d has an invalid URL", i+1)
		}
		if seen[output.URL] {
			return fmt.Errorf("SRT output %d has a duplicate destination", i+1)
		}
		seen[output.URL] = true
	}
	return nil
}
