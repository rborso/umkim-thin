package recoveryhttp

import "log"

func logMailFailure(err error) {
	// Message delivery failures are logged without addresses or tokens.
	log.Printf("account email: %v", err)
}

func logEnrollFailure(err error) {
	// Sanitized stage only; the handler never reveals it to the browser.
	log.Printf("recovery enrollment refused: %v", err)
}
