package funnel

import "fmt"

func (k Key) requestBodyLimit() int64 {
	if k.MaxRequestBodyMiB != nil && *k.MaxRequestBodyMiB > 0 {
		return int64(min(*k.MaxRequestBodyMiB, maxProviderBodyBytes>>20)) << 20
	}
	return defaultProviderBodyBytes
}

// Read the size policy without reserving a request or cloning usage history.
// Authorization still runs before dispatch, once the model is known.
func (s *Store) providerBodyLimit(value string) int64 {
	limit, _ := s.lookupBodyLimit(value)
	return limit
}

func (s *Store) lookupBodyLimit(value string) (int64, bool) {
	if value == "" {
		return defaultProviderBodyBytes, false
	}
	hash := digest(value)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range s.state.Keys {
		if k.Hash == hash {
			return k.requestBodyLimit(), true
		}
	}
	return defaultProviderBodyBytes, false
}

func requestBodyLimitMessage(limit int64) string {
	return fmt.Sprintf("Request body too large. Maximum for this key: %d MiB.", limit>>20)
}
