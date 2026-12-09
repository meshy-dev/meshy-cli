package inspect

// mat4 is a 4x4 matrix in glTF's column-major order: element (row r,
// column c) is m[c*4+r].
type mat4 [16]float64

func identity() mat4 {
	return mat4{0: 1, 5: 1, 10: 1, 15: 1}
}

// mul is m × o.
func (m mat4) mul(o mat4) mat4 {
	var r mat4
	for c := range 4 {
		for row := range 4 {
			s := 0.0
			for k := range 4 {
				s += m[k*4+row] * o[c*4+k]
			}
			r[c*4+row] = s
		}
	}
	return r
}

// apply places point p: m × (p, 1). glTF node matrices are affine, so the
// fourth row is not used.
func (m mat4) apply(p [3]float64) [3]float64 {
	var r [3]float64
	for row := range 3 {
		r[row] = m[row]*p[0] + m[4+row]*p[1] + m[8+row]*p[2] + m[12+row]
	}
	return r
}

// addScaled adds w × o to m, as skinning blends joint matrices.
func (m *mat4) addScaled(o mat4, w float64) {
	for i := range m {
		m[i] += w * o[i]
	}
}

// localMatrix is a node's transform: its matrix, or translation × rotation
// × scale. When a property is malformed it returns the identity and names
// the property.
func localMatrix(node map[string]any) (mat4, string) {
	if v, ok := node["matrix"]; ok {
		n, ok := numbers(v, 16)
		if !ok {
			return identity(), "matrix is not 16 finite numbers"
		}
		var m mat4
		copy(m[:], n)
		return m, ""
	}
	t, s, q := []float64{0, 0, 0}, []float64{1, 1, 1}, []float64{0, 0, 0, 1}
	for _, p := range []struct {
		key string
		dst *[]float64
	}{{"translation", &t}, {"rotation", &q}, {"scale", &s}} {
		v, ok := node[p.key]
		if !ok {
			continue
		}
		n, ok := numbers(v, len(*p.dst))
		if !ok {
			return identity(), p.key + " is not " + map[int]string{3: "3", 4: "4"}[len(*p.dst)] + " finite numbers"
		}
		*p.dst = n
	}
	// The rotation matrix of the unit quaternion (x, y, z, w), each column
	// scaled, then translated: T × R × S.
	x, y, z, w := q[0], q[1], q[2], q[3]
	return mat4{
		(1 - 2*(y*y+z*z)) * s[0], 2 * (x*y + z*w) * s[0], 2 * (x*z - y*w) * s[0], 0,
		2 * (x*y - z*w) * s[1], (1 - 2*(x*x+z*z)) * s[1], 2 * (y*z + x*w) * s[1], 0,
		2 * (x*z + y*w) * s[2], 2 * (y*z - x*w) * s[2], (1 - 2*(x*x+y*y)) * s[2], 0,
		t[0], t[1], t[2], 1,
	}, ""
}
