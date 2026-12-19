package conversation

import "errors"

var ErrDeliveryMode = errors.New("workflow: invalid delivery mode")

type DeliveryMode string

const (
	DeliveryOneAtATime DeliveryMode = "one-at-a-time"
	DeliveryAll        DeliveryMode = "all"
)

func ParseDeliveryMode(value string) (DeliveryMode, error) {
	switch DeliveryMode(value) {
	case "", DeliveryOneAtATime:
		return DeliveryOneAtATime, nil
	case DeliveryAll:
		return DeliveryAll, nil
	default:
		return "", ErrDeliveryMode
	}
}

// LiveModes reads the queue modes from the settings when they are asked
// for; a value that does not parse counts as unset.
func LiveModes(read func() (string, string)) func() (DeliveryMode, DeliveryMode) {
	if read == nil {
		return nil
	}
	return func() (DeliveryMode, DeliveryMode) {
		steer, follow := read()
		steerMode, err := ParseDeliveryMode(steer)
		if err != nil {
			steerMode = ""
		}
		followMode, err := ParseDeliveryMode(follow)
		if err != nil {
			followMode = ""
		}
		return steerMode, followMode
	}
}

func normalizeDeliveryMode(mode DeliveryMode) DeliveryMode {
	if mode == "" {
		return DeliveryOneAtATime
	}
	return mode
}
