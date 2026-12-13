package styles

import (
	"fmt"
	"math"
	"testing"
)

type testVec [3]float64
type testMat [3]testVec

type testSaturation struct {
	dir   [2]float64
	coeff [5]float64
}

var (
	testLinearSRGBToLMS = testMat{
		{0.4122214694707629, 0.5363325372617349, 0.0514459932675022},
		{0.2119034958178251, 0.6806995506452344, 0.1073969535369405},
		{0.0883024591900564, 0.2817188391361215, 0.6299787016738222},
	}
	testLMSToLab = testMat{
		{0.210454268309314, 0.793617774702305, -0.0040720430116193},
		{1.9779985324311684, -2.42859224204858, 0.450593709617411},
		{0.0259040424655478, 0.7827717124575296, -0.8086757549230774},
	}
	testLabToLMS = testMat{
		{1, 0.3963377773761749, 0.2158037573099136},
		{1, -0.1055613458156586, -0.0638541728258133},
		{1, -0.0894841775298119, -1.2914855480194092},
	}
	testLMSToLinearSRGB = testMat{
		{4.0767416360759583, -3.3077115392580629, 0.2309699031821043},
		{-1.2684379732850315, 2.6097573492876882, -0.341319376002657},
		{-0.0041960761386756, -0.7034186179359362, 1.7076146940746117},
	}
	testSaturationFit = [3]testSaturation{
		{dir: [2]float64{-1.8817031, -0.80936501}, coeff: [5]float64{1.19086277, 1.76576728, 0.59662641, 0.75515197, 0.56771245}},
		{dir: [2]float64{1.8144408, -1.19445267}, coeff: [5]float64{0.73956515, -0.45954404, 0.08285427, 0.12541073, -0.14503204}},
		{dir: [2]float64{0.13110758, 1.81333971}, coeff: [5]float64{1.35733652, -0.00915799, -1.1513021, -0.50559606, 0.00692167}},
	}
	testOKHSLK1 = 0.206
	testOKHSLK2 = 0.03
	testOKHSLK3 = (1 + testOKHSLK1) / (1 + testOKHSLK2)
)

func testMultiply(m testMat, v testVec) testVec {
	return testVec{
		m[0][0]*v[0] + m[0][1]*v[1] + m[0][2]*v[2],
		m[1][0]*v[0] + m[1][1]*v[1] + m[1][2]*v[2],
		m[2][0]*v[0] + m[2][1]*v[1] + m[2][2]*v[2],
	}
}

func testOKHSLToOKLabLightness(x float64) float64 {
	return (x*x + testOKHSLK1*x) / (testOKHSLK3 * (x + testOKHSLK2))
}

func testLinearToSRGB(v float64) float64 {
	if v > 0.0031308 {
		return 1.055*math.Pow(v, 1.0/2.4) - 0.055
	}
	return 12.92 * v
}

func testOKLabToLinearSRGB(lab testVec) testVec {
	lms := testMultiply(testLabToLMS, lab)
	cubed := testVec{
		math.Pow(lms[0], 3),
		math.Pow(lms[1], 3),
		math.Pow(lms[2], 3),
	}
	return testMultiply(testLMSToLinearSRGB, cubed)
}

func testLMSSlopes(a, b float64) testVec {
	return testVec{
		testLabToLMS[0][1]*a + testLabToLMS[0][2]*b,
		testLabToLMS[1][1]*a + testLabToLMS[1][2]*b,
		testLabToLMS[2][1]*a + testLabToLMS[2][2]*b,
	}
}

func testMaxSaturation(a, b float64) float64 {
	channel := 2
	for i := 0; i < 2; i++ {
		if testSaturationFit[i].dir[0]*a+testSaturationFit[i].dir[1]*b > 1 {
			channel = i
			break
		}
	}
	fit := testSaturationFit[channel].coeff
	weights := testLMSToLinearSRGB[channel]
	saturation := fit[0] + fit[1]*a + fit[2]*b + fit[3]*a*a + fit[4]*a*b
	slopes := testLMSSlopes(a, b)
	base := testVec{1 + saturation*slopes[0], 1 + saturation*slopes[1], 1 + saturation*slopes[2]}
	dot := func(values testVec) float64 {
		return weights[0]*values[0] + weights[1]*values[1] + weights[2]*values[2]
	}
	f := dot(testVec{math.Pow(base[0], 3), math.Pow(base[1], 3), math.Pow(base[2], 3)})
	f1 := dot(testVec{
		3 * slopes[0] * base[0] * base[0],
		3 * slopes[1] * base[1] * base[1],
		3 * slopes[2] * base[2] * base[2],
	})
	f2 := dot(testVec{
		6 * slopes[0] * slopes[0] * base[0],
		6 * slopes[1] * slopes[1] * base[1],
		6 * slopes[2] * slopes[2] * base[2],
	})
	return saturation - (f*f1)/(f1*f1-0.5*f*f2)
}

func testCusp(a, b float64) [2]float64 {
	saturation := testMaxSaturation(a, b)
	linear := testOKLabToLinearSRGB(testVec{1, saturation * a, saturation * b})
	lightness := math.Cbrt(1 / math.Max(linear[0], math.Max(linear[1], linear[2])))
	return [2]float64{lightness, lightness * saturation}
}

func testMaxChroma(a, b, lightness float64, peak [2]float64) float64 {
	if lightness <= peak[0] {
		return peak[1] * lightness / peak[0]
	}
	t := peak[1] * (lightness - 1) / (peak[0] - 1)
	slopes := testLMSSlopes(a, b)
	lms := testVec{lightness + t*slopes[0], lightness + t*slopes[1], lightness + t*slopes[2]}
	cubes := testVec{math.Pow(lms[0], 3), math.Pow(lms[1], 3), math.Pow(lms[2], 3)}
	first := testVec{
		3 * slopes[0] * lms[0] * lms[0],
		3 * slopes[1] * lms[1] * lms[1],
		3 * slopes[2] * lms[2] * lms[2],
	}
	second := testVec{
		6 * slopes[0] * slopes[0] * lms[0],
		6 * slopes[1] * slopes[1] * lms[1],
		6 * slopes[2] * slopes[2] * lms[2],
	}
	best := math.MaxFloat64
	for i := 0; i < 3; i++ {
		row := testLMSToLinearSRGB[i]
		f := row[0]*cubes[0] + row[1]*cubes[1] + row[2]*cubes[2] - 1
		f1 := row[0]*first[0] + row[1]*first[1] + row[2]*first[2]
		f2 := row[0]*second[0] + row[1]*second[1] + row[2]*second[2]
		u := f1 / (f1*f1 - 0.5*f*f2)
		if u < 0 {
			continue
		}
		step := -f * u
		if step < best {
			best = step
		}
	}
	return t + best
}

func testChromaStops(l, a, b float64) [3]float64 {
	peak := testCusp(a, b)
	cMax := testMaxChroma(a, b, l, peak)
	k := cMax / math.Min(l*(peak[1]/peak[0]), (1-l)*(peak[1]/(1-peak[0])))
	midS := 0.11516993 + 1/(7.4477897+4.1590124*b+
		a*(-2.19557347+1.75198401*b+a*(-2.13704948-10.02301043*b+a*(-4.24894561+5.38770819*b+4.69891013*a))))
	midT := 0.11239642 + 1/(1.6132032-0.68124379*b+
		a*(0.40370612+0.90148123*b+a*(-0.27087943+0.6122399*b+a*(0.00299215-0.45399568*b-0.14661872*a))))
	cMid := 0.9 * k * math.Sqrt(math.Sqrt(1/(math.Pow(1/(l*midS), 4)+math.Pow(1/((1-l)*midT), 4))))
	c0 := math.Sqrt(1 / (math.Pow(1/(l*0.4), 2) + math.Pow(1/((1-l)*0.8), 2)))
	return [3]float64{c0, cMid, cMax}
}

func testOKHSLToRGB(hue, saturation, lightness float64) (int, int, int) {
	l := testOKHSLToOKLabLightness(lightness)
	lab := testVec{l, 0, 0}
	if l > 0 && l < 1 && saturation > 0 {
		angle := 2 * math.Pi * math.Mod(math.Mod(hue, 360)+360, 360) / 360
		a := math.Cos(angle)
		b := math.Sin(angle)
		stops := testChromaStops(l, a, b)
		c0, cMid, cMax := stops[0], stops[1], stops[2]
		var chroma float64
		if saturation < 0.8 {
			t := 1.25 * saturation
			k1 := 0.8 * c0
			chroma = (t * k1) / (1 - (1-k1/cMid)*t)
		} else {
			t := 5 * (saturation - 0.8)
			k1 := (0.2 * cMid * cMid * 1.25 * 1.25) / c0
			chroma = cMid + (t*k1)/(1-(1-k1/(cMax-cMid))*t)
		}
		lab = testVec{l, chroma * a, chroma * b}
	}
	linear := testOKLabToLinearSRGB(lab)
	channel := func(v float64) int {
		return int(math.Round(math.Min(1, math.Max(0, testLinearToSRGB(v))) * 255))
	}
	return channel(linear[0]), channel(linear[1]), channel(linear[2])
}

func testHex(r, g, b int) string {
	return fmt.Sprintf("#%02x%02x%02x", r, g, b)
}

func TestThemeConstantsMatchOKHSL(t *testing.T) {
	cases := []struct {
		name string
		hex  string
		h    float64
		s    float64
		l    float64
	}{
		{"text", HexText, 234, 3, 89},
		{"muted", HexMuted, 229, 6, 67},
		{"dim", HexDim, 229, 8, 56},
		{"accent", HexAccent, 295, 50, 67},
		{"blue", HexBlue, 232, 54, 67},
		{"green", HexGreen, 159, 59, 67},
		{"red", HexRed, 20, 72, 67},
		{"yellow", HexYellow, 83, 88, 67},
		{"userMessageBg", HexUserMessageBg, 233, 41, 24},
		{"selectedBg", HexSelectedBg, 233, 41, 24},
		{"toolPendingBg", HexToolPendingBg, 229, 5, 24},
		{"toolSuccessBg", HexToolSuccessBg, 158, 46, 25},
		{"toolErrorBg", HexToolErrorBg, 19, 54, 25},
		{"border", HexBorder, 231, 57, 65},
		{"borderAccent", HexBorderAccent, 295, 53, 64},
		{"borderMuted", HexBorderMuted, 229, 8, 53},
		{"thinkingText", HexThinkingText, 226, 7, 65},
		{"thinkingOff", HexThinkingOff, 229, 8, 49},
		{"thinkingMinimal", HexThinkingMinimal, 232, 20, 52},
		{"thinkingLow", HexThinkingLow, 232, 45, 54},
		{"thinkingMedium", HexThinkingMedium, 263, 59, 56},
		{"thinkingHigh", HexThinkingHigh, 295, 73, 59},
		{"thinkingXhigh", HexThinkingXhigh, 337, 81, 61},
		{"thinkingMax", HexThinkingMax, 20, 99, 63},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, g, b := testOKHSLToRGB(tc.h, tc.s/100, tc.l/100)
			want := testHex(r, g, b)
			if tc.hex != want {
				t.Fatalf("%s = %s, want %s", tc.name, tc.hex, want)
			}
		})
	}
}
