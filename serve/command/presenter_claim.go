package command

import (
	"crypto/sha256"
	"fmt"
)

// The question presenter holds a session-local kernel object while it runs:
// the Asks presenter program claims it and the runtime's supervisor reads it.
// Both take its name from here, the one package the two programs already
// share. The name holds the account, as several accounts can run in one
// Windows session, and the runtime endpoint, as an explicit runtime has a
// presenter of its own.

// QuestionPresenterClaim is the claim of account's presenter (a SID in
// string form) for endpoint; "" is the installed runtime.
func QuestionPresenterClaim(account, endpoint string) string {
	return fmt.Sprintf(`Local\OpenAbstractions.QuestionPresenter.%x.%s`, sha256.Sum256([]byte(endpoint)), account)
}

// EarlierQuestionPresenterClaim is the claim presenters of 0.9.0 up to
// 0.9.1 preview 6 hold for endpoint. It names no account.
func EarlierQuestionPresenterClaim(endpoint string) string {
	return fmt.Sprintf(`Local\OpenAbstractions.QuestionPresenter.%x`, sha256.Sum256([]byte(endpoint)))
}
