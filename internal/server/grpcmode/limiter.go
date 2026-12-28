package grpcmode

import (
	"math"
	"net/netip"
	"sync"
	"time"
)

const (
	maxLimiterKeys = 10000               // предел числа ключей в каждой таблице
	trustedTTL     = 30 * 24 * time.Hour // сколько помнить адрес успешного входа
)

// limit разрешает burst неудачных попыток подряд, затем одну за interval.
type limit struct {
	burst    float64
	interval time.Duration
}

// Попытки с одного адреса для одного логина восстанавливаются медленнее, чем
// общий лимит логина, поэтому один атакующий не может закрыть вход владельцу.
var (
	pairLimit    = limit{burst: 5, interval: 30 * time.Second}
	addressLimit = limit{burst: 30, interval: 3 * time.Second}
	loginLimit   = limit{burst: 30, interval: 10 * time.Second}
)

type pairKey struct {
	login   string
	address string
}

// bucket хранит число неудачных попыток, которое со временем уменьшается до нуля.
type bucket struct {
	level   float64
	updated time.Time
}

type buckets[K comparable] map[K]bucket

func (b buckets[K]) level(key K, lim limit, now time.Time) float64 {
	item, ok := b[key]
	if !ok {
		return 0
	}
	return max(0, item.level-now.Sub(item.updated).Seconds()/lim.interval.Seconds())
}

// wait возвращает время до следующей разрешенной попытки.
func (b buckets[K]) wait(key K, lim limit, now time.Time) time.Duration {
	excess := b.level(key, lim, now) + 1 - lim.burst
	if excess <= 0 {
		return 0
	}
	return time.Duration(math.Ceil(excess * float64(lim.interval)))
}

func (b buckets[K]) add(key K, lim limit, now time.Time, delta float64) {
	level := b.level(key, lim, now) + delta
	if level <= 0 {
		delete(b, key)
		return
	}
	if _, ok := b[key]; !ok && len(b) >= maxLimiterKeys {
		b.shrink(lim, now)
	}
	b[key] = bucket{level: level, updated: now}
}

// shrink удаляет восстановившиеся ключи, а если их нет - ключ с наименьшим
// числом попыток.
func (b buckets[K]) shrink(lim limit, now time.Time) {
	var lowest K
	lowestLevel := math.Inf(1)
	for key := range b {
		level := b.level(key, lim, now)
		if level == 0 {
			delete(b, key)
		} else if level < lowestLevel {
			lowest, lowestLevel = key, level
		}
	}
	if len(b) >= maxLimiterKeys {
		delete(b, lowest)
	}
}

// loginLimiter ограничивает подбор паролей. Нулевое значение готово к работе.
type loginLimiter struct {
	mu        sync.Mutex
	now       func() time.Time // подменяется в тестах
	pairs     buckets[pairKey]
	addresses buckets[string]
	logins    buckets[string]
	trusted   map[pairKey]time.Time // адреса, с которых владелец уже входил
}

func (l *loginLimiter) init() time.Time {
	if l.pairs == nil {
		l.pairs = buckets[pairKey]{}
		l.addresses = buckets[string]{}
		l.logins = buckets[string]{}
		l.trusted = map[pairKey]time.Time{}
	}
	if l.now == nil {
		return time.Now()
	}
	return l.now()
}

// limiterKey объединяет адреса IPv6 одной сети /64: они обычно принадлежат одному клиенту.
func limiterKey(login string, address string) pairKey {
	ip, err := netip.ParseAddr(address)
	if err == nil {
		ip = ip.Unmap().WithZone("")
		address = ip.String()
		if ip.Is6() {
			address = netip.PrefixFrom(ip, 64).Masked().String()
		}
	}
	return pairKey{login: login, address: address}
}

// acquire заранее учитывает попытку как неудачную, чтобы параллельные запросы не
// обходили лимит. Если попытка запрещена, возвращает время ожидания.
func (l *loginLimiter) acquire(login string, address string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.init()
	key := limiterKey(login, address)

	wait := max(l.addresses.wait(key.address, addressLimit, now), l.pairs.wait(key, pairLimit, now))
	// Распределенная атака на логин не должна мешать входу с известных адресов.
	if now.Sub(l.trusted[key]) > trustedTTL {
		wait = max(wait, l.logins.wait(login, loginLimit, now))
	}
	if wait > 0 {
		return wait
	}
	l.addresses.add(key.address, addressLimit, now, 1)
	l.pairs.add(key, pairLimit, now, 1)
	l.logins.add(login, loginLimit, now, 1)
	return 0
}

// release возвращает попытку, которая не была неудачной проверкой пароля.
func (l *loginLimiter) release(login string, address string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.init()
	key := limiterKey(login, address)
	l.addresses.add(key.address, addressLimit, now, -1)
	l.pairs.add(key, pairLimit, now, -1)
	l.logins.add(login, loginLimit, now, -1)
}

// trust запоминает адрес, с которого выполнен успешный вход, и сбрасывает его неудачи.
func (l *loginLimiter) trust(login string, address string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.init()
	key := limiterKey(login, address)
	delete(l.pairs, key)
	if _, ok := l.trusted[key]; !ok && len(l.trusted) >= maxLimiterKeys {
		var oldest pairKey
		oldestTime := now
		for k, t := range l.trusted {
			if !t.After(oldestTime) {
				oldest, oldestTime = k, t
			}
		}
		delete(l.trusted, oldest)
	}
	l.trusted[key] = now
}
