package api

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMediaTokenFromReference(t *testing.T) {
	token := "eyJkIjoyLCJrIjoicGx1Z2luLWltYWdlcy8xL3gucG5nIn0.sig-abc"

	require.Equal(t, token, mediaTokenFromReference("/media/"+token))
	require.Equal(t, token, mediaTokenFromReference("https://aiapi.zjuaim.com/media/"+token))
	require.Equal(t, token, mediaTokenFromReference("https://aiapi.zjuaim.com/media/"+token+"?v=2"))
	require.Equal(t, token, mediaTokenFromReference("https://aiapi.zjuaim.com/media/"+token+"#frag"))
	require.Equal(t, "", mediaTokenFromReference("https://example.com/x.png"))
	require.Equal(t, "", mediaTokenFromReference("data:image/png;base64,AAAA"))
}

func TestEncodeImageDataURL(t *testing.T) {
	// A minimal PNG header so DetectContentType can name the media type.
	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0}

	encoded := encodeImageDataURL(png)
	require.True(t, strings.HasPrefix(encoded, "data:image/png;base64,"), encoded)
	require.True(t, strings.HasSuffix(encoded, "iVBORw0KGgoAAAAA"), encoded)
}
