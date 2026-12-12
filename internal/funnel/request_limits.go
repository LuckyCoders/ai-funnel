package funnel

import "fmt"

const defaultProviderBodyBytes = 50 << 20

func (k Key) requestBodyLimit() int64 {
	if k.MaxRequestBodyMiB != nil && *k.MaxRequestBodyMiB > 0 {
		return int64(min(*k.MaxRequestBodyMiB, maxProviderBodyBytes>>20)) << 20
	}
	return defaultProviderBodyBytes
}

// Read the size policy without reserving a request or cloning usage history.
// Authorization still runs before dispatch, once the model is known.
func (s *Store) providerBodyLimit(value string) int64 {
	if value == "" {
		return defaultProviderBodyBytes
	}
	hash := digest(value)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range s.state.Keys {
		if k.Hash == hash {
			return k.requestBodyLimit()
		}
	}
	return defaultProviderBodyBytes
}

func requestBodyLimitMessage(limit int64) string {
	return fmt.Sprintf("Request body too large. Maximum for this key: %d MiB.", limit>>20)
}
