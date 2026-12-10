package history

type Rates struct {
	WireBytesPerSec    int64
	DecodedBytesPerSec int64
	Workers            int
}

func DefaultRates(background bool) Rates {
	if background {
		return Rates{WireBytesPerSec: 250_000, DecodedBytesPerSec: 4 << 20, Workers: 2}
	}
	return Rates{WireBytesPerSec: 1_000_000, DecodedBytesPerSec: 8 << 20, Workers: 2}
}

func (t *Transport) SetRates(Rates) {}
