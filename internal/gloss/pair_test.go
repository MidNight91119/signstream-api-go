package gloss

import "encoding/json"

// unmarshalPair decodes a two-element JSON array [in, out].
func unmarshalPair(b []byte, in, out any) error {
	var pair [2]json.RawMessage
	if err := json.Unmarshal(b, &pair); err != nil {
		return err
	}
	if err := json.Unmarshal(pair[0], in); err != nil {
		return err
	}
	return json.Unmarshal(pair[1], out)
}
