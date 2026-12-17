package main

import (
	"errors"
	"math"
	"strconv"
	"time"
)

var errSeekTrackChanged = errors.New("the track changed before seeking")
var errSeekUnavailable = errors.New("the current track cannot be seeked")

func parseSeekPosition(raw string) (float64, error) {
	position, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(position) || math.IsInf(position, 0) || position < 0 || position > float64((1<<63-1)/int64(time.Second)) {
		return 0, errors.New("position must be a finite, non-negative number of seconds")
	}
	return position, nil
}
