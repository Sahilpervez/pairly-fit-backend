package geo

import (
	"math"

	"github.com/mmcloughlin/geohash"
)

const defaultPrecision = 5

func Encode(lat, lng float64) string {
	return geohash.EncodeWithPrecision(lat, lng, defaultPrecision)
}

func Neighbors(hash string) []string {
	neighbors := geohash.Neighbors(hash)
	return append([]string{hash}, neighbors...)
}

const earthRadiusKm = 6371.0

func Distance(lat1, lng1, lat2, lng2 float64) float64 {
	dLat := toRad(lat2 - lat1)
	dLng := toRad(lng2 - lng1)
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(toRad(lat1))*math.Cos(toRad(lat2))*
			math.Sin(dLng/2)*math.Sin(dLng/2)
	c := 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
	return earthRadiusKm * c
}

func toRad(deg float64) float64 {
	return deg * math.Pi / 180
}
