package acp

import (
	"bytes"
	"encoding/json"
	"sync"
)

type borrowed []byte

func (b *borrowed) UnmarshalJSON(data []byte) error {
	*b = retain(data, aliasesInput())
	return nil
}

type probeCapture struct {
	data []byte
}

func (p *probeCapture) UnmarshalJSON(data []byte) error {
	p.data = data
	return nil
}

var aliasesInput = sync.OnceValue(probeAliasing)

func probeAliasing() bool {
	buf := []byte(`{"v":{}}`)
	var probe struct {
		V probeCapture `json:"v"`
	}
	if err := json.Unmarshal(buf, &probe); err != nil || len(probe.V.data) == 0 {
		return false
	}
	pos := bytes.LastIndexByte(buf, '{')
	if pos < 0 || pos+1 >= len(buf) {
		return false
	}
	buf[pos] = '['
	aliased := probe.V.data[0] == '['
	buf[pos] = '{'
	return aliased
}

func retain(data []byte, alias bool) []byte {
	if alias {
		return data
	}
	return append([]byte(nil), data...)
}
