package openai

import "encoding/binary"

// upsampler turns a 16 kHz s16le mono stream into 24 kHz by linear
// interpolation, across chunk boundaries: output sample k sits at input
// position 2k/3. The zero value starts a new stream.
type upsampler struct {
	k    int64  // next output sample
	n    int64  // input samples consumed before the current chunk
	last int16  // the previous chunk's last sample
	odd  []byte // a half sample left over from the previous chunk
}

// push takes the next chunk of the stream and returns the 24 kHz samples
// it completes. Output lags the input by one sample: the last input
// sample is needed to interpolate up to it.
func (u *upsampler) push(pcm []byte) []byte {
	if len(u.odd) > 0 {
		pcm = append(append([]byte{}, u.odd...), pcm...)
		u.odd = nil
	}
	if len(pcm)%2 == 1 {
		u.odd = []byte{pcm[len(pcm)-1]}
		pcm = pcm[:len(pcm)-1]
	}
	count := int64(len(pcm) / 2)
	if count == 0 {
		return nil
	}
	sample := func(i int64) int32 {
		if i < u.n {
			return int32(u.last)
		}
		return int32(int16(binary.LittleEndian.Uint16(pcm[2*(i-u.n):])))
	}
	total := u.n + count
	out := make([]byte, 0, (count*3/2+2)*2)
	for {
		pos := u.k * 2
		i, frac := pos/3, int32(pos%3)
		if i+1 >= total {
			break
		}
		a, b := sample(i), sample(i+1)
		out = binary.LittleEndian.AppendUint16(out, uint16(int16(a+(b-a)*frac/3)))
		u.k++
	}
	u.last = int16(binary.LittleEndian.Uint16(pcm[len(pcm)-2:]))
	u.n = total
	return out
}
