package core

import (
	"slices"
	"strings"
)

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

func normalizeDeliveryMode(mode DeliveryMode) DeliveryMode {
	if mode == "" {
		return DeliveryOneAtATime
	}
	return mode
}

type Queue struct {
	Steering []string `json:"steering"`
	FollowUp []string `json:"followUp"`
}

// Text joins every queued message, steering first, as the composer restores it.
func (q Queue) Text() string {
	return strings.Join(append(slices.Clone(q.Steering), q.FollowUp...), "\n\n")
}

func queueFromItems(items []queueItem) Queue {
	queue := Queue{Steering: []string{}, FollowUp: []string{}}
	for _, item := range items {
		if !item.user {
			continue
		}
		if item.steer {
			queue.Steering = append(queue.Steering, item.text)
			continue
		}
		queue.FollowUp = append(queue.FollowUp, item.text)
	}
	return queue
}
