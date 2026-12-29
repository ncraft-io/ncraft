package http

import (
	"testing"

	jsoniter "github.com/json-iterator/go"
	"github.com/mojo-lang/mojo/go/pkg/mojo/core"
	"github.com/stretchr/testify/assert"
)

func TestEnvelopedResponseCodec_Decode(t *testing.T) {
	json := `{
		"code": "400",
		"message": "Invalid Arguments",
		"data": null
	}`

	resp := &EnvelopedResponse{}
	err := jsoniter.UnmarshalFromString(json, resp)
	assert.NoError(t, err)
	assert.NotNil(t, resp.Error)
}

func TestEnvelopedResponseCodec_Encode(t *testing.T) {
	resp := &EnvelopedResponse{
		Error: core.NewErrorFrom(400, "Invalid Arguments"),
	}

	out, err := jsoniter.Marshal(resp)
	assert.NoError(t, err)
	assert.NotEmpty(t, out)

	response := &EnvelopedResponse{}
	err = jsoniter.Unmarshal(out, response)
	assert.NoError(t, err)
	assert.Equal(t, resp.Error.Message, response.Error.Message)
}

// The Java Result and Pagination clients consume the flattened envelope.
// Round-tripping through the Go codec alone would miss a wire format change.
func TestEnvelopedResponseClientContract(t *testing.T) {
	cases := []struct {
		name     string
		response EnvelopedResponse
		want     string
	}{
		{"page", EnvelopedResponse{
			Data:       []map[string]string{{"id": "u1"}},
			TotalCount: 8, NextPageToken: "next",
		}, `{"data":[{"id":"u1"}],"totalCount":8,"nextPageToken":"next"}`},
		{"error", EnvelopedResponse{
			Error: core.NewErrorFrom(400, "Invalid Arguments"),
		}, `{"code":"400","message":"Invalid Arguments","data":null}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := jsoniter.Marshal(&tc.response)
			if assert.NoError(t, err) {
				assert.JSONEq(t, tc.want, string(payload))
			}
		})
	}
}
