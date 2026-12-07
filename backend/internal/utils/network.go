package utils

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/binary"
	"encoding/gob"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"maps/backend/internal/types"
)

const (
	networkV2Magic = "OMAPNET2"
	extraV2Magic   = "OMAPEXT2"
)

type CompactStopTime struct {
	TripIdx int32
	StopIdx int32
	ATime   uint32
	DTime   uint32
	Seq     uint16
}

type networkV2Header struct {
	Stops            []types.Stop
	Routes           []types.Route
	Trips            []types.Trip
	Transfers        []types.Transfer
	ParentsStations  []types.ParentsStation
	PositionsInTrain []types.PositionInTrain
	ExtraIDs         []string
	StopTimesCount   uint32
}

type extraV2Payload struct {
	Calendars     []types.Calendar
	CalendarDates []types.CalendarDate
	BikeParkings  []types.BikeParking
	ShapeIDs      []string
	ShapeCounts   []uint32
	ShapePoints   [][2]float64
}

func resolveCompactID(idx int32, primary []string, extra []string) string {
	if idx >= 0 && int(idx) < len(primary) {
		return primary[idx]
	}
	if idx < 0 {
		ei := int(-idx - 1)
		if ei >= 0 && ei < len(extra) {
			return extra[ei]
		}
	}
	return ""
}

func SaveNetworkCompact(w io.Writer, net *types.Network, stopTimes []CompactStopTime, extraIDs []string, enriched bool) error {
	if _, err := io.WriteString(w, networkV2Magic); err != nil {
		return err
	}
	var flags [1]byte
	if enriched {
		flags[0] = 1
	}
	if _, err := w.Write(flags[:]); err != nil {
		return err
	}

	gw, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return err
	}
	hdr := networkV2Header{
		Stops:            net.Stops,
		Routes:           net.Routes,
		Trips:            net.Trips,
		Transfers:        net.Transfers,
		ParentsStations:  net.ParentsStations,
		PositionsInTrain: net.PositionsInTrain,
		ExtraIDs:         extraIDs,
		StopTimesCount:   uint32(len(stopTimes)),
	}
	var hdrBuf bytes.Buffer
	if err := gob.NewEncoder(&hdrBuf).Encode(&hdr); err != nil {
		_ = gw.Close()
		return err
	}
	var lenBuf [4]byte
	binary.LittleEndian.PutUint32(lenBuf[:], uint32(hdrBuf.Len()))
	if _, err := gw.Write(lenBuf[:]); err != nil {
		_ = gw.Close()
		return err
	}
	if _, err := gw.Write(hdrBuf.Bytes()); err != nil {
		_ = gw.Close()
		return err
	}
	hdrBuf.Reset()

	const recSize = 18
	const batchRows = 4096
	buf := make([]byte, 0, batchRows*recSize)
	for _, st := range stopTimes {
		var rec [recSize]byte
		binary.LittleEndian.PutUint32(rec[0:4], uint32(st.TripIdx))
		binary.LittleEndian.PutUint32(rec[4:8], uint32(st.StopIdx))
		binary.LittleEndian.PutUint32(rec[8:12], st.ATime)
		binary.LittleEndian.PutUint32(rec[12:16], st.DTime)
		binary.LittleEndian.PutUint16(rec[16:18], st.Seq)
		buf = append(buf, rec[:]...)
		if len(buf) >= batchRows*recSize {
			if _, err := gw.Write(buf); err != nil {
				_ = gw.Close()
				return err
			}
			buf = buf[:0]
		}
	}
	if len(buf) > 0 {
		if _, err := gw.Write(buf); err != nil {
			_ = gw.Close()
			return err
		}
	}
	return gw.Close()
}

func SaveExtraCompact(w io.Writer, calendars []types.Calendar, calendarDates []types.CalendarDate, bikeParkings []types.BikeParking, shapeIDs []string, shapeCounts []uint32, shapePoints [][2]float64) error {
	if _, err := io.WriteString(w, extraV2Magic); err != nil {
		return err
	}
	gw, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return err
	}
	payload := extraV2Payload{
		Calendars:     calendars,
		CalendarDates: calendarDates,
		BikeParkings:  bikeParkings,
		ShapeIDs:      shapeIDs,
		ShapeCounts:   shapeCounts,
		ShapePoints:   shapePoints,
	}
	if err := gob.NewEncoder(gw).Encode(&payload); err != nil {
		_ = gw.Close()
		return err
	}
	return gw.Close()
}

func LoadNetwork(path ...string) (*types.Network, error) {
	net, _, err := LoadNetworkWithProgress(nil, path...)
	return net, err
}

func LoadNetworkWithProgress(bar *ProgressBar, path ...string) (*types.Network, bool, error) {
	filePath := "data/processed/network.bin"
	if len(path) > 0 && path[0] != "" {
		filePath = path[0]
	}

	file, err := os.Open(filePath)
	if err != nil {
		return nil, false, err
	}
	defer file.Close()

	var fileSize int64
	if fi, err := file.Stat(); err == nil {
		fileSize = fi.Size()
		if bar != nil && fileSize > 0 {
			bar.SetTotal(fileSize)
		}
	}

	var magic [8]byte
	if _, err := io.ReadFull(file, magic[:]); err != nil {
		return nil, false, err
	}

	if string(magic[:]) == networkV2Magic {
		var flags [1]byte
		if _, err := io.ReadFull(file, flags[:]); err != nil {
			return nil, false, err
		}
		if bar != nil {
			bar.Add(9)
		}
		enriched := flags[0]&1 != 0

		var r io.Reader = file
		if bar != nil {
			r = &ProgressReader{R: file, Bar: bar}
		}
		br := bufio.NewReaderSize(r, 256*1024)
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, false, err
		}
		defer gz.Close()

		var lenBuf [4]byte
		if _, err := io.ReadFull(gz, lenBuf[:]); err != nil {
			return nil, false, err
		}
		hdrLen := int64(binary.LittleEndian.Uint32(lenBuf[:]))

		var hdr networkV2Header
		if err := gob.NewDecoder(io.LimitReader(gz, hdrLen)).Decode(&hdr); err != nil {
			return nil, false, err
		}

		tripIDs := make([]string, len(hdr.Trips))
		for i := range hdr.Trips {
			tripIDs[i] = hdr.Trips[i].TID
		}
		stopIDs := make([]string, len(hdr.Stops))
		for i := range hdr.Stops {
			stopIDs[i] = hdr.Stops[i].SID
		}

		stopTimes := make([]types.StopTime, hdr.StopTimesCount)
		const recSize = 18
		const batchRows = 4096
		buf := make([]byte, batchRows*recSize)
		remaining := int(hdr.StopTimesCount)
		outIdx := 0
		for remaining > 0 {
			nRows := min(remaining, batchRows)
			chunk := buf[:nRows*recSize]
			if _, err := io.ReadFull(gz, chunk); err != nil {
				return nil, false, err
			}
			for j := 0; j < nRows; j++ {
				off := j * recSize
				tIdx := int32(binary.LittleEndian.Uint32(chunk[off : off+4]))
				sIdx := int32(binary.LittleEndian.Uint32(chunk[off+4 : off+8]))
				stopTimes[outIdx] = types.StopTime{
					TID:   resolveCompactID(tIdx, tripIDs, hdr.ExtraIDs),
					SId:   resolveCompactID(sIdx, stopIDs, hdr.ExtraIDs),
					ATime: types.GTFSTime(binary.LittleEndian.Uint32(chunk[off+8 : off+12])),
					DTime: types.GTFSTime(binary.LittleEndian.Uint32(chunk[off+12 : off+16])),
					Seq:   binary.LittleEndian.Uint16(chunk[off+16 : off+18]),
				}
				outIdx++
			}
			remaining -= nRows
		}
		if bar != nil {
			bar.Finish()
		}

		return &types.Network{
			Stops:            hdr.Stops,
			Routes:           hdr.Routes,
			Trips:            hdr.Trips,
			StopTimes:        stopTimes,
			Transfers:        hdr.Transfers,
			ParentsStations:  hdr.ParentsStations,
			PositionsInTrain: hdr.PositionsInTrain,
		}, enriched, nil
	}

	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, false, err
	}
	var r io.Reader = file
	if bar != nil {
		r = &ProgressReader{R: file, Bar: bar}
	}
	br := bufio.NewReaderSize(r, 256*1024)

	var net types.Network
	if fileSize > 100<<20 {
		net.StopTimes = make([]types.StopTime, 0, int(fileSize/65))
	}
	if err := gob.NewDecoder(br).Decode(&net); err != nil {
		return nil, false, err
	}
	if bar != nil {
		bar.Finish()
	}
	return &net, false, nil
}

func LoadExtra(path ...string) (*types.ExtraData, error) {
	extra, shapeIDs, shapeCounts, shapePoints, err := LoadExtraFast(nil, path...)
	if err != nil {
		return nil, err
	}
	if len(shapeIDs) > 0 && len(extra.Shapes) == 0 {
		extra.Shapes = make([]types.ShapePoint, 0, len(shapePoints))
		offset := 0
		for i, sid := range shapeIDs {
			cnt := int(shapeCounts[i])
			for j := 0; j < cnt && offset+j < len(shapePoints); j++ {
				pt := shapePoints[offset+j]
				extra.Shapes = append(extra.Shapes, types.ShapePoint{
					ShapeID: sid,
					Lat:     pt[0],
					Lon:     pt[1],
					Seq:     uint32(j),
				})
			}
			offset += cnt
		}
	}
	return extra, nil
}

func LoadExtraFast(bar *ProgressBar, path ...string) (*types.ExtraData, []string, []uint32, [][2]float64, error) {
	filePath := "data/processed/extra.bin"
	if len(path) > 0 && path[0] != "" {
		filePath = path[0]
	}

	file, err := os.Open(filePath)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	defer file.Close()

	if fi, err := file.Stat(); err == nil && bar != nil && fi.Size() > 0 {
		bar.SetTotal(fi.Size())
	}

	var magic [8]byte
	if _, err := io.ReadFull(file, magic[:]); err != nil {
		return nil, nil, nil, nil, err
	}

	if string(magic[:]) == extraV2Magic {
		if bar != nil {
			bar.Add(8)
		}
		var r io.Reader = file
		if bar != nil {
			r = &ProgressReader{R: file, Bar: bar}
		}
		br := bufio.NewReaderSize(r, 256*1024)
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		defer gz.Close()

		var payload extraV2Payload
		if err := gob.NewDecoder(gz).Decode(&payload); err != nil {
			return nil, nil, nil, nil, err
		}
		if bar != nil {
			bar.Finish()
		}
		extra := &types.ExtraData{
			Calendars:     payload.Calendars,
			CalendarDates: payload.CalendarDates,
			BikeParkings:  payload.BikeParkings,
		}
		return extra, payload.ShapeIDs, payload.ShapeCounts, payload.ShapePoints, nil
	}

	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, nil, nil, nil, err
	}
	var r io.Reader = file
	if bar != nil {
		r = &ProgressReader{R: file, Bar: bar}
	}
	br := bufio.NewReaderSize(r, 256*1024)

	var extra types.ExtraData
	if err := gob.NewDecoder(br).Decode(&extra); err != nil {
		return nil, nil, nil, nil, err
	}
	if bar != nil {
		bar.Finish()
	}
	return &extra, nil, nil, nil, nil
}

func IndexStopsByID(stops []types.Stop) map[string]types.Stop {
	m := make(map[string]types.Stop, len(stops)*2)
	for _, s := range stops {
		m[s.SID] = s
		if clean := IdRemoveIDFMPrefix(s.SID); clean != s.SID {
			m[clean] = s
		}
	}
	return m
}

func IndexRoutesByID(routes []types.Route) map[string]types.Route {
	m := make(map[string]types.Route, len(routes)*2)
	for _, r := range routes {
		m[r.RID] = r
		if clean := IdRemoveIDFMPrefix(r.RID); clean != r.RID {
			m[clean] = r
		}
	}
	return m
}

func IndexTripsByID(trips []types.Trip) map[string]types.Trip {
	m := make(map[string]types.Trip, len(trips)*2)
	for _, t := range trips {
		m[t.TID] = t
		if clean := IdRemoveIDFMPrefix(t.TID); clean != t.TID {
			m[clean] = t
		}
	}
	return m
}

func IndexStopTimesByTripID(stopTimes []types.StopTime) map[string][]types.StopTime {
	m := make(map[string][]types.StopTime)
	for _, st := range stopTimes {
		m[st.TID] = append(m[st.TID], st)
	}
	return m
}

func IndexTransfersByFromStop(transfers []types.Transfer) map[string][]types.Transfer {
	m := make(map[string][]types.Transfer)
	for _, tr := range transfers {
		m[tr.FromSID] = append(m[tr.FromSID], tr)
	}
	return m
}

func IndexPositionInTrainsByTripKey(positionInTrain []types.PositionInTrain) map[string]types.PositionInTrain {
	m := make(map[string]types.PositionInTrain, len(positionInTrain))
	for _, pit := range positionInTrain {
		keyRaw := fmt.Sprintf("%s-%s;%s", pit.FromSID, pit.ToSID, pit.RID)
		m[keyRaw] = pit
		keyClean := fmt.Sprintf("%s-%s;%s", IdRemoveIDFMPrefix(pit.FromSID), IdRemoveIDFMPrefix(pit.ToSID), IdRemoveIDFMPrefix(pit.RID))
		if keyClean != keyRaw {
			m[keyClean] = pit
		}
	}
	return m
}

func EnrichParentsStations(net *types.Network) {
	enrichParentsStationsWithIter(net, func(yield func(tid, sid string)) {
		for _, st := range net.StopTimes {
			yield(st.TID, st.SId)
		}
	})
}

func EnrichParentsStationsCompact(net *types.Network, stopTimes []CompactStopTime, extraIDs []string) {
	tripIDs := make([]string, len(net.Trips))
	for i := range net.Trips {
		tripIDs[i] = net.Trips[i].TID
	}
	stopIDs := make([]string, len(net.Stops))
	for i := range net.Stops {
		stopIDs[i] = net.Stops[i].SID
	}
	enrichParentsStationsWithIter(net, func(yield func(tid, sid string)) {
		for _, st := range stopTimes {
			yield(resolveCompactID(st.TripIdx, tripIDs, extraIDs), resolveCompactID(st.StopIdx, stopIDs, extraIDs))
		}
	})
}

func enrichParentsStationsWithIter(net *types.Network, iterStopTimes func(yield func(tid, sid string))) {
	if len(net.ParentsStations) == 0 {
		return
	}

	childrenByParent := make(map[string][]types.Stop, len(net.ParentsStations))
	stopsByCleanID := make(map[string]types.Stop, len(net.Stops))
	stopIDToParentID := make(map[string]string, len(net.Stops))

	for _, s := range net.Stops {
		cleanSID := IdRemoveIDFMPrefix(s.SID)
		stopsByCleanID[cleanSID] = s

		cleanPID := IdRemoveIDFMPrefix(s.ParentStation)
		targetPID := cleanSID
		if cleanPID != "" {
			childrenByParent[cleanPID] = append(childrenByParent[cleanPID], s)
			targetPID = cleanPID
		}
		stopIDToParentID[s.SID] = targetPID
		stopIDToParentID[cleanSID] = targetPID
	}

	tripToRoute := make(map[string]string, len(net.Trips))
	for _, t := range net.Trips {
		tripToRoute[t.TID] = t.RID
	}

	parentRouteIDs := make(map[string]map[string]struct{}, len(net.ParentsStations))
	iterStopTimes(func(tid, sid string) {
		pID, ok := stopIDToParentID[sid]
		if !ok {
			return
		}
		rID := tripToRoute[tid]
		if rID == "" {
			return
		}
		routesSet := parentRouteIDs[pID]
		if routesSet == nil {
			routesSet = make(map[string]struct{})
			parentRouteIDs[pID] = routesSet
		}
		routesSet[rID] = struct{}{}
	})

	routesByID := IndexRoutesByID(net.Routes)

	for i := range net.ParentsStations {
		p := &net.ParentsStations[i]
		cleanPID := IdRemoveIDFMPrefix(p.PID)
		p.PID = cleanPID
		children := childrenByParent[cleanPID]

		if len(children) > 0 {
			p.ChildrenStops = make([]string, len(children))
			for j, c := range children {
				p.ChildrenStops[j] = IdRemoveIDFMPrefix(c.SID)
			}
		}

		switch len(children) {
		case 0:
			if st, ok := stopsByCleanID[cleanPID]; ok {
				p.Lat, p.Lon = st.Lat, st.Long
			}
		case 1:
			p.Lat, p.Lon = children[0].Lat, children[0].Long
		case 2:
			if CoordsGetDistance(children[0].Long, children[0].Lat, children[1].Long, children[1].Lat) <= 0.030 {
				p.Lat = (children[0].Lat + children[1].Lat) / 2.0
				p.Lon = (children[0].Long + children[1].Long) / 2.0
			} else {
				p.Lat, p.Lon = children[0].Lat, children[0].Long
			}
		default:
			var sumLat, sumLon float64
			for _, c := range children {
				sumLat += c.Lat
				sumLon += c.Long
			}
			p.Lat = sumLat / float64(len(children))
			p.Lon = sumLon / float64(len(children))
		}

		rIDs := parentRouteIDs[cleanPID]
		if len(rIDs) > 0 {
			type routeKey struct {
				name  string
				rtype types.RouteType
			}
			seenRoutes := make(map[routeKey]bool)
			p.Routes = make([]types.ParentsStationRoute, 0, len(rIDs))

			for rID := range rIDs {
				r, ok := routesByID[rID]
				if !ok {
					continue
				}
				name := r.SName
				if name == "" {
					name = r.LName
				}
				key := routeKey{name: name, rtype: r.RType}
				if seenRoutes[key] {
					continue
				}
				seenRoutes[key] = true

				p.Routes = append(p.Routes, types.ParentsStationRoute{
					RID:   IdRemoveIDFMPrefix(r.RID),
					Name:  name,
					Color: r.Color,
					RType: r.RType,
					Picto: r.Picto,
				})
			}

			slices.SortFunc(p.Routes, func(a, b types.ParentsStationRoute) int {
				if a.RType != b.RType {
					return cmp.Compare(a.RType, b.RType)
				}
				return strings.Compare(a.Name, b.Name)
			})
		}
	}
}

func EnrichRoutesWithPictos(routes []types.Route, lines []types.LineReferentiel) {
	if len(lines) == 0 || len(routes) == 0 {
		return
	}
	pictoMap := make(map[string]string, len(lines))
	for _, l := range lines {
		cleanID := IdRemoveIDFMPrefix(l.IDLine)
		if cleanID == "" {
			continue
		}
		if pictoID := ExtractPictoID(l.Picto); pictoID != "" {
			pictoMap[cleanID] = pictoID
		}
	}

	for i := range routes {
		cleanRID := IdRemoveIDFMPrefix(routes[i].RID)
		if picto, ok := pictoMap[cleanRID]; ok {
			routes[i].Picto = picto
		}
	}
}

type vehicleInfo struct {
	image    string
	carriage string
}

var (
	rerVehicles = map[string]vehicleInfo{
		"A": {image: "IDFM-rer-a.png"},
		"B": {image: "IDFM-rer-b.png", carriage: "IDFM-rer-b-carriage.png"},
		"C": {image: "IDFM-rer-c.png"},
		"D": {image: "IDFM-rer-d.png"},
		"E": {image: "IDFM-rer-ng.png"},
	}

	trainVehicles = map[string]vehicleInfo{
		"H": {image: "IDFM-train-francilien.png"},
		"J": {image: "IDFM-train-francilien.png"},
		"K": {image: "IDFM-train-francilien.png"},
		"L": {image: "IDFM-train-francilien.png"},
		"P": {image: "IDFM-train-francilien.png"},
		"N": {image: "IDFM-train-regio2n.png"},
		"R": {image: "IDFM-train-regio2n.png"},
		"U": {image: "IDFM-rer-c.png"},
	}

	metroVehicles = map[string]vehicleInfo{
		"1":  {image: "IDFM-metro-1.png"},
		"2":  {image: "IDFM-metro-2.png"},
		"3":  {image: "IDFM-metro-3.png"},
		"3B": {image: "IDFM-metro-3b.png"},
		"4":  {image: "IDFM-metro-4.png"},
		"5":  {image: "IDFM-metro-5.png"},
		"6":  {image: "IDFM-metro-6.png"},
		"7":  {image: "IDFM-metro-7.png"},
		"7B": {image: "IDFM-metro-7b.png"},
		"8":  {image: "IDFM-metro-8.png"},
		"9":  {image: "IDFM-metro-9.png"},
		"10": {image: "IDFM-metro-10.png"},
		"11": {image: "IDFM-metro-11.png"},
		"12": {image: "IDFM-metro-12.png"},
		"13": {image: "IDFM-metro-13.png"},
		"14": {image: "IDFM-metro-14.png"},
		"15": {image: "IDFM-metro-14.png"},
		"16": {image: "IDFM-metro-14.png"},
		"17": {image: "IDFM-metro-14.png"},
		"18": {image: "IDFM-metro-14.png"},
	}

	tramVehicles = map[string]vehicleInfo{
		"T1": {image: "IDFM-tram-1.png"}, "1": {image: "IDFM-tram-1.png"},
		"T2": {image: "IDFM-tram-2.png"}, "2": {image: "IDFM-tram-2.png"},
		"T3A": {image: "IDFM-tram-3a.png"}, "3A": {image: "IDFM-tram-3a.png"},
		"T3B": {image: "IDFM-tram-3b.png"}, "3B": {image: "IDFM-tram-3b.png"},
		"T4": {image: "IDFM-tram-4.png"}, "4": {image: "IDFM-tram-4.png"},
		"T5": {image: "IDFM-tram-5.png"}, "5": {image: "IDFM-tram-5.png"},
		"T6": {image: "IDFM-tram-6.png"}, "6": {image: "IDFM-tram-6.png"},
		"T7": {image: "IDFM-tram-7.png"}, "7": {image: "IDFM-tram-7.png"},
		"T8": {image: "IDFM-tram-8.png"}, "8": {image: "IDFM-tram-8.png"},
		"T9": {image: "IDFM-tram-9.png"}, "9": {image: "IDFM-tram-9.png"},
		"T10": {image: "IDFM-tram-10.png"}, "10": {image: "IDFM-tram-10.png"},
		"T11": {image: "IDFM-tram-11.png"}, "11": {image: "IDFM-tram-11.png"},
		"T12": {image: "IDFM-tram-12.png"}, "12": {image: "IDFM-tram-12.png"},
		"T13": {image: "IDFM-tram-13.png"}, "13": {image: "IDFM-tram-13.png"},
	}

	busArticulatedLines = map[string]bool{
		"PC": true, "91": true, "183": true, "272": true, "26": true, "38": true,
		"43": true, "62": true, "80": true, "95": true, "ROISSYBUS": true, "ORLYBUS": true,
	}
)

func resolveVehicleForRoute(r *types.Route) (image, carriage string) {
	sname := strings.TrimSpace(r.SName)
	snameUpper := strings.ToUpper(sname)
	lnameUpper := strings.ToUpper(strings.TrimSpace(r.LName))

	if (sname == "A" || sname == "B" || sname == "C" || sname == "D" || sname == "E") &&
		(r.RType == types.RouteTypeTrain || strings.Contains(lnameUpper, "RER")) {
		if v, ok := rerVehicles[sname]; ok {
			return v.image, v.carriage
		}
	}

	if (sname == "H" || sname == "J" || sname == "K" || sname == "L" || sname == "N" ||
		sname == "P" || sname == "R" || sname == "U" || sname == "V") && r.RType == types.RouteTypeTrain {
		if v, ok := trainVehicles[sname]; ok {
			return v.image, v.carriage
		}
		return "IDFM-train-ter.png", ""
	}

	if r.RType == types.RouteTypeMetro || strings.Contains(lnameUpper, "MÉTRO") || strings.Contains(lnameUpper, "METRO") {
		if v, ok := metroVehicles[snameUpper]; ok {
			return v.image, v.carriage
		}
		return "IDFM-metro-1.png", ""
	}

	if r.RType == types.RouteTypeTram {
		if v, ok := tramVehicles[snameUpper]; ok {
			return v.image, v.carriage
		}
		return "IDFM-tram-1.png", ""
	}

	if r.RType == types.RouteTypeAerialLift || r.RType == types.RouteTypeCableTram || r.RType == types.RouteTypeFunicular ||
		strings.Contains(lnameUpper, "CÂBLE") || strings.Contains(lnameUpper, "CABLE") {
		return "IDFM-cable.png", ""
	}

	if r.RType == types.RouteTypeBus {
		switch {
		case strings.Contains(snameUpper, "TZEN") || strings.Contains(lnameUpper, "TZEN") ||
			snameUpper == "TVM" || snameUpper == "393":
			return "IDFM-bus-tzen.png", ""
		case strings.HasPrefix(snameUpper, "N") && len(sname) <= 4:
			return "IDFM-bus-noctilien.png", ""
		case busArticulatedLines[snameUpper]:
			return "IDFM-bus-articule.png", ""
		case strings.Contains(lnameUpper, "NAVETTE") || strings.Contains(lnameUpper, "ELECTRIQUE") ||
			strings.Contains(lnameUpper, "APTIS") || snameUpper == "TRAVERSIERE" || snameUpper == "TUB":
			return "IDFM-bus-electrique.png", ""
		default:
			return "IDFM-bus-default.png", ""
		}
	}

	return "IDFM-bus-default.png", ""
}

func EnrichRoutesWithVehicles(routes []types.Route) {
	for i := range routes {
		routes[i].VehicleImage, routes[i].VehicleCarriage = resolveVehicleForRoute(&routes[i])
	}
}

func EnrichTripsHeadsignWithTerminus(net *types.Network) {
	if len(net.Trips) == 0 || len(net.StopTimes) == 0 {
		return
	}
	enrichTripsHeadsignWithIter(net, func(yield func(tid, sid string, seq uint16)) {
		for _, st := range net.StopTimes {
			yield(st.TID, st.SId, st.Seq)
		}
	})
}

func EnrichTripsHeadsignCompact(net *types.Network, stopTimes []CompactStopTime, extraIDs []string) {
	if len(net.Trips) == 0 || len(stopTimes) == 0 {
		return
	}
	tripIDs := make([]string, len(net.Trips))
	for i := range net.Trips {
		tripIDs[i] = net.Trips[i].TID
	}
	stopIDs := make([]string, len(net.Stops))
	for i := range net.Stops {
		stopIDs[i] = net.Stops[i].SID
	}
	enrichTripsHeadsignWithIter(net, func(yield func(tid, sid string, seq uint16)) {
		for _, st := range stopTimes {
			yield(resolveCompactID(st.TripIdx, tripIDs, extraIDs), resolveCompactID(st.StopIdx, stopIDs, extraIDs), st.Seq)
		}
	})
}

func enrichTripsHeadsignWithIter(net *types.Network, iterStopTimes func(yield func(tid, sid string, seq uint16))) {
	stopIdxByID := make(map[string]int32, len(net.Stops)*2)
	for i, s := range net.Stops {
		idx := int32(i + 1)
		stopIdxByID[s.SID] = idx
		if clean := IdRemoveIDFMPrefix(s.SID); clean != s.SID {
			stopIdxByID[clean] = idx
		}
	}

	tripIdxByID := make(map[string]int32, len(net.Trips))
	for i := range net.Trips {
		tid := net.Trips[i].TID
		idx := int32(i)
		tripIdxByID[tid] = idx
		if clean := IdRemoveIDFMPrefix(tid); clean != tid {
			if _, exists := tripIdxByID[clean]; !exists {
				tripIdxByID[clean] = idx
			}
		}
	}

	best := make([]uint64, len(net.Trips))
	iterStopTimes(func(tid, sid string, seq uint16) {
		tIdx, ok := tripIdxByID[tid]
		if !ok {
			return
		}
		seqKey := uint64(seq) + 1
		if seqKey >= (best[tIdx] >> 32) {
			best[tIdx] = (seqKey << 32) | uint64(stopIdxByID[sid])
		}
	})

	for i := range net.Trips {
		if b := best[i]; b != 0 {
			if sIdx := uint32(b); sIdx > 0 {
				if name := net.Stops[sIdx-1].Name; name != "" {
					net.Trips[i].Headsign = name
				}
			}
		}
	}
}
