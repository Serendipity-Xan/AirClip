package api

import "time"

type routePolicy struct {
	Mask   int    `json:"mask"`
	A      int64  `json:"a"`
	B      int64  `json:"b"`
	At     int64  `json:"at"`
	Source string `json:"source"`
}

func (p routePolicy) valid(me, peer string) bool {
	return p.Mask >= 1 && p.Mask <= 7 && p.A >= 0 && p.B >= 0 && p.A < 1<<60 && p.B < 1<<60 && p.At >= 0 && (p.Source == me || p.Source == peer)
}
func (p routePolicy) dominates(q routePolicy) bool {
	return p.A >= q.A && p.B >= q.B && (p.A > q.A || p.B > q.B)
}
func (r *pairRoute) legacyEdit(device string, mask int) {
	p := r.Policy
	p.A = max(p.A, r.Other.A)
	p.B = max(p.B, r.Other.B)
	if device == r.A {
		p.A++
	} else {
		p.B++
	}
	p.At = time.Now().UnixMilli()
	p.Source = device
	p.Mask = mask
	r.Policy, r.Other = p, routePolicy{}
}
func (r *pairRoute) receive(device, peer string, p routePolicy) {
	q := r.Policy
	if q.Mask == 0 && r.Mask != 0 && p.A == 0 && p.B == 0 {
		// A PC discovering a phone for the first time must not replace a stored
		// legacy selection with the default for newly paired devices.
		r.Policy = routePolicy{Mask: r.Mask, Source: r.A, A: 1}
		return
	}
	if p == q {
		if r.Waiting == device {
			r.Waiting = ""
		}
		return
	}
	if p == r.Other || q.dominates(p) || r.Other.dominates(p) {
		return
	}
	if q.Mask != 0 && !p.dominates(q) {
		now := time.Now().UnixMilli()
		if q.Mask != p.Mask && (q.At == 0 || p.At == 0 || q.At > now+300000 || p.At > now+300000 || max(p.At, q.At)-min(p.At, q.At) <= 2000) {
			// Return the opposite proposal to each device until one sends an edit
			// that has observed both. No acknowledgement gates the file service.
			r.Other = p
			return
		}
		if p.At < q.At || p.At == q.At && p.Source <= q.Source {
			return
		}
	}
	r.Policy, r.Other = p, routePolicy{}
	r.Mask = p.Mask
	r.Revision++
	r.Waiting = peer
	if p.Source == peer {
		r.Waiting = ""
	}
}
