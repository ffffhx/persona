package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// upstreamInvalidArgument: c's turn ended on the model service's bare generic 400 its runtime vouches for (the code,
// kind transient, words that name no cause). Ahead of permanent 400 words, but never continued by the manager: the turn
// stops on a card offering Switch model and Retry.
func upstreamInvalidArgument(c proto.Session) bool {
	return c.TurnErrorCode == proto.TurnErrorUpstreamInvalidArgument && c.TurnErrorKind == proto.TurnErrorTransient &&
		turnrecovery.InvalidArgumentWords(c.TurnError)
}
