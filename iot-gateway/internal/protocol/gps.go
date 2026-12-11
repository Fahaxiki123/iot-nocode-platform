package protocol

import (
	"math"
	"strings"
)

const (
	earthA  = 6378245.0
	earthEE = 0.00669342162296594323
	xPi     = math.Pi * 3000.0 / 180.0
)

// ConvertGPSFormat converts raw numeric coordinate into decimal degrees.
// Supports "float_deg" (already decimal degrees after scale/offset) and "ddmm" (NMEA degree-minute format, e.g. 12009.306 -> 120 + 9.306/60).
func ConvertGPSFormat(val float64, format string) float64 {
	if strings.EqualFold(strings.TrimSpace(format), GPSFormatDDMM) {
		sign := 1.0
		if val < 0 {
			sign = -1.0
			val = -val
		}
		// If value looks like unscaled integer ddmmmmmm (e.g. 120093060), normalize first if > 18000.
		if val > 18000.0 {
			for val > 18000.0 {
				val /= 10.0
			}
		}
		deg := math.Floor(val / 100.0)
		minutes := val - deg*100.0
		return sign * (deg + minutes/60.0)
	}
	return val
}

// AlignToWGS84 converts coordinates from WGS84, GCJ02, or BD09 into unified WGS84 decimal degrees.
func AlignToWGS84(lon, lat float64, coordSystem string) (float64, float64) {
	switch strings.ToUpper(strings.TrimSpace(coordSystem)) {
	case CoordGCJ02:
		return gcj02ToWGS84(lon, lat)
	case CoordBD09:
		gcjLon, gcjLat := bd09ToGCJ02(lon, lat)
		return gcj02ToWGS84(gcjLon, gcjLat)
	default:
		return roundCoord(lon), roundCoord(lat)
	}
}

// IsValidGPS checks whether (lon, lat) is a valid non-zero geographic coordinate.
func IsValidGPS(lon, lat float64) bool {
	if math.IsNaN(lon) || math.IsNaN(lat) || math.IsInf(lon, 0) || math.IsInf(lat, 0) {
		return false
	}
	if math.Abs(lon) < 1e-7 && math.Abs(lat) < 1e-7 {
		return false
	}
	return lon >= -180.0 && lon <= 180.0 && lat >= -90.0 && lat <= 90.0
}

func roundCoord(v float64) float64 {
	return math.Round(v*1e6) / 1e6
}

func outOfChina(lon, lat float64) bool {
	return lon < 72.004 || lon > 137.8347 || lat < 0.8293 || lat > 55.8271
}

func bd09ToGCJ02(bdLon, bdLat float64) (float64, float64) {
	x := bdLon - 0.0065
	y := bdLat - 0.006
	z := math.Sqrt(x*x+y*y) - 0.00002*math.Sin(y*xPi)
	theta := math.Atan2(y, x) - 0.000003*math.Cos(x*xPi)
	return z * math.Cos(theta), z * math.Sin(theta)
}

func gcj02ToWGS84(gcjLon, gcjLat float64) (float64, float64) {
	if outOfChina(gcjLon, gcjLat) {
		return roundCoord(gcjLon), roundCoord(gcjLat)
	}
	dLon, dLat := deltaGCJ(gcjLon, gcjLat)
	wgsLon := gcjLon - dLon
	wgsLat := gcjLat - dLat
	// One refinement iteration for sub-meter accuracy
	dLon2, dLat2 := deltaGCJ(wgsLon, wgsLat)
	wgsLon = gcjLon - dLon2
	wgsLat = gcjLat - dLat2
	return roundCoord(wgsLon), roundCoord(wgsLat)
}

func deltaGCJ(lon, lat float64) (float64, float64) {
	dLat := transformLat(lon-105.0, lat-35.0)
	dLon := transformLon(lon-105.0, lat-35.0)
	radLat := lat / 180.0 * math.Pi
	magic := math.Sin(radLat)
	magic = 1 - earthEE*magic*magic
	sqrtMagic := math.Sqrt(magic)
	dLat = (dLat * 180.0) / ((earthA * (1 - earthEE)) / (magic * sqrtMagic) * math.Pi)
	dLon = (dLon * 180.0) / (earthA / sqrtMagic * math.Cos(radLat) * math.Pi)
	return dLon, dLat
}

func transformLat(x, y float64) float64 {
	ret := -100.0 + 2.0*x + 3.0*y + 0.2*y*y + 0.1*x*y + 0.2*math.Sqrt(math.Abs(x))
	ret += (20.0*math.Sin(6.0*x*math.Pi) + 20.0*math.Sin(2.0*x*math.Pi)) * 2.0 / 3.0
	ret += (20.0*math.Sin(y*math.Pi) + 40.0*math.Sin(y/3.0*math.Pi)) * 2.0 / 3.0
	ret += (160.0*math.Sin(y/12.0*math.Pi) + 320.0*math.Sin(y*math.Pi/30.0)) * 2.0 / 3.0
	return ret
}

func transformLon(x, y float64) float64 {
	ret := 300.0 + x + 2.0*y + 0.1*x*x + 0.1*x*y + 0.1*math.Sqrt(math.Abs(x))
	ret += (20.0*math.Sin(6.0*x*math.Pi) + 20.0*math.Sin(2.0*x*math.Pi)) * 2.0 / 3.0
	ret += (20.0*math.Sin(x*math.Pi) + 40.0*math.Sin(x/3.0*math.Pi)) * 2.0 / 3.0
	ret += (150.0*math.Sin(x/12.0*math.Pi) + 300.0*math.Sin(x/30.0*math.Pi)) * 2.0 / 3.0
	return ret
}
