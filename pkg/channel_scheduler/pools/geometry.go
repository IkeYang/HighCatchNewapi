package pools

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"slices"
)

const eps = 1e-9

var (
	ErrNoPlan    = errors.New("no_feasible_mix")
	ErrComplex   = errors.New("solver_resource_limit")
	ErrPrecision = errors.New("solver_precision")
)

type vector = []float64
type face struct {
	a vector
	b float64
}
type polytope struct {
	vertices []vector
	faces    []face
}
type geometry struct {
	ctx context.Context
	err error
}

func dot(a, b vector) float64 {
	var total float64
	for i, v := range a {
		total += v * b[i]
	}
	return total
}
func scaled(a vector, k float64) vector {
	out := make(vector, len(a))
	for i, x := range a {
		out[i] = x * k
	}
	return out
}
func diff(a, b vector) vector {
	out := make(vector, len(a))
	for i, x := range a {
		out[i] = x - b[i]
	}
	return out
}
func mixture(vertices []vector, weights vector) vector {
	out := make(vector, len(vertices[0]))
	for i, v := range vertices {
		if weights[i] == 0 {
			continue
		}
		for j, x := range v {
			out[j] += weights[i] * x
		}
	}
	return out
}

func simplex(allowed []bool) polytope {
	var p polytope
	for i, ok := range allowed {
		if ok {
			point := make(vector, len(allowed))
			point[i] = 1
			p.vertices = append(p.vertices, point)
		}
	}
	return p
}

func canonical(points []vector) []vector {
	unique := make([]vector, 0, len(points))
	seen := make(map[string]int, len(points))
	for _, point := range points {
		x := slices.Clone(point)
		var sum float64
		for i, val := range x {
			if val < eps {
				x[i] = 0
			}
			sum += x[i]
		}
		if sum <= 0 {
			continue
		}
		key := make([]byte, 0, len(x)*8)
		for i := range x {
			x[i] /= sum
			if x[i] > 0 {
				key = binary.AppendUvarint(key, uint64(i+1))
				key = binary.AppendUvarint(key, uint64(math.Round(x[i]*1e10)))
			}
		}
		if pos, ok := seen[string(key)]; ok {
			unique[pos] = x
			continue
		}
		seen[string(key)] = len(unique)
		unique = append(unique, x)
	}
	return unique
}

// Each vertex is incident to all zero-coordinate faces and to its tight
// cutting planes. Two vertices are adjacent exactly when their common
// incident faces contain no other vertex. Bitsets avoid recomputing a dense
// matrix product for every pair, without imposing a ten-channel limit.
func incidence(p polytope) [][]uint64 {
	n := len(p.vertices[0])
	words := (n + len(p.faces) + 63) / 64
	masks := make([][]uint64, len(p.vertices))
	for i, x := range p.vertices {
		mask := make([]uint64, words)
		for j, val := range x {
			if val < 2e-9 {
				mask[j/64] |= 1 << (j % 64)
			}
		}
		for j, f := range p.faces {
			if math.Abs(dot(f.a, x)-f.b) < 2e-9 {
				k := n + j
				mask[k/64] |= 1 << (k % 64)
			}
		}
		masks[i] = mask
	}
	return masks
}
func adjacent(m [][]uint64, i, j int) bool {
next:
	for k, row := range m {
		if k == i || k == j {
			continue
		}
		for w, u := range row {
			if (m[i][w]&m[j][w])&^u != 0 {
				continue next
			}
		}
		return false
	}
	return true
}

func (g *geometry) ok() bool {
	if g.err == nil {
		g.err = g.ctx.Err()
	}
	return g.err == nil
}

func (g *geometry) clip(p polytope, a vector, b float64) polytope {
	if !g.ok() || len(p.vertices) == 0 {
		return polytope{}
	}
	d := make(vector, len(p.vertices))
	kept := make([]vector, 0, len(d))
	var outside []int
	for i, x := range p.vertices {
		d[i] = dot(a, x) - b
		if d[i] <= eps {
			kept = append(kept, x)
		} else {
			outside = append(outside, i)
		}
	}
	if len(outside) == 0 {
		return p
	}
	if len(kept) == 0 {
		return polytope{}
	}
	masks := incidence(p)
	steps := 0
	for i, v := range p.vertices {
		if d[i] >= -eps {
			continue
		}
		for _, j := range outside {
			steps++
			if steps%256 == 0 && !g.ok() {
				return polytope{}
			}
			if !adjacent(masks, i, j) {
				continue
			}
			t := d[i] / (d[i] - d[j])
			pt := make(vector, len(v))
			for k, x := range v {
				pt[k] = x + t*(p.vertices[j][k]-x)
			}
			kept = append(kept, pt)
			if len(kept)*len(a) > 2_000_000 {
				g.err = ErrComplex
				return polytope{}
			}
		}
	}
	return polytope{vertices: canonical(kept), faces: append(slices.Clone(p.faces), face{a, b})}
}
func (g *geometry) lower(p polytope, a vector, b float64) polytope {
	return g.clip(p, scaled(a, -1), -b)
}
func (g *geometry) frontier(p polytope, a vector, b float64) polytope {
	if next := g.lower(p, a, b); len(next.vertices) > 0 || g.err != nil {
		return next
	}
	best := math.Inf(-1)
	for _, x := range p.vertices {
		best = max(best, dot(a, x))
	}
	out := polytope{faces: p.faces}
	for _, x := range p.vertices {
		if dot(a, x) >= best-eps {
			out.vertices = append(out.vertices, x)
		}
	}
	return out
}
func (g *geometry) split(p polytope, a vector, b float64) []polytope {
	above, below := false, false
	for _, x := range p.vertices {
		d := dot(a, x) - b
		above = above || d > eps
		below = below || d < -eps
	}
	if !above || !below {
		return []polytope{p}
	}
	return []polytope{g.clip(p, a, b), g.lower(p, a, b)}
}

// Project z onto the affine hull of the current support via a thin QR
// factorization. The first coefficient enforces the sum-to-one equality.
func affine(points []vector, z vector) (vector, error) {
	n := len(points) - 1
	q := make([]vector, n)
	r := make([]vector, n)
	rhs := make(vector, n)
	target := diff(z, points[0])
	for j := range n {
		v := diff(points[j+1], points[0])
		r[j] = make(vector, j+1)
		for i := range j {
			c := dot(q[i], v)
			r[j][i] = c
			for k := range v {
				v[k] -= c * q[i][k]
			}
		}
		length := math.Sqrt(dot(v, v))
		if length < 1e-12 {
			return nil, ErrPrecision
		}
		r[j][j] = length
		q[j] = scaled(v, 1/length)
		rhs[j] = dot(target, q[j])
	}
	first := 1.
	for j := n - 1; j >= 0; j-- {
		rhs[j] /= r[j][j]
		first -= rhs[j]
		for k := range j {
			rhs[k] -= rhs[j] * r[j][k]
		}
	}
	return append(vector{first}, rhs...), nil
}
func (g *geometry) project(points []vector, z vector) (vector, float64, error) {
	if len(points) == 0 {
		return nil, 0, ErrNoPlan
	}
	start := points[0]
	best := math.Inf(1)
	for _, v := range points {
		d := diff(v, z)
		if n := dot(d, d); n < best {
			best = n
			start = v
		}
	}
	support := []vector{start}
	a := vector{1}
	for range max(200, 4*len(z)) {
		if !g.ok() {
			return nil, 0, g.err
		}
		x := mixture(support, a)
		d := diff(x, z)
		v := points[0]
		best = dot(v, d)
		for _, pt := range points[1:] {
			if score := dot(pt, d); score < best {
				best = score
				v = pt
			}
		}
		gap := dot(diff(x, v), d)
		if gap < 1e-11 {
			out := canonical([]vector{x})
			if len(out) == 0 {
				return nil, 0, ErrPrecision
			}
			return out[0], max(0, gap), nil
		}
		support = append(support, v)
		a = append(a, 0)
		for range len(z) + 2 {
			target, err := affine(support, z)
			if err != nil {
				return nil, 0, err
			}
			if slices.Min(target) >= -1e-12 {
				for i := range target {
					target[i] = max(0, target[i])
				}
				a = target
				break
			}
			t := math.Inf(1)
			for i, y := range target {
				if y < -1e-12 {
					t = min(t, a[i]/(a[i]-y))
				}
			}
			count := 0
			for i, y := range a {
				val := y + t*(target[i]-y)
				if val > 1e-11 {
					support[count] = support[i]
					a[count] = val
					count++
				}
			}
			if count == 0 {
				return nil, 0, ErrPrecision
			}
			support, a = support[:count], a[:count]
		}
	}
	return nil, 0, ErrPrecision
}
