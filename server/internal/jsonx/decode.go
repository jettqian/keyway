// Package jsonx 用于需要保留原始数字精度的 JSON 转发。
package jsonx

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// Decode 保留动态字段的数字字面值，与 json.Unmarshal 一样只接受单个 JSON 值。
func Decode(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("JSON 后存在多余内容")
	}
	return nil
}
