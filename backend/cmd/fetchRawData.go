package cmd

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"maps/backend/internal/types"
	"maps/backend/internal/utils"
)

var DataUrls = []struct {
	Name     string
	Url      string
	FileType string
	Path     string
}{
	{
		Name:     "gtfs",
		Url:      "https://eu.ftp.opendatasoft.com/stif/GTFS/IDFM-gtfs.zip",
		FileType: "zip",
	},
	{
		Name:     "parents_station.csv",
		Url:      "https://data.iledefrance-mobilites.fr/api/explore/v2.1/catalog/datasets/zones-de-correspondance/exports/csv",
		FileType: "csv",
	},
	{
		Name:     "position_in_train.csv",
		Url:      "https://data.iledefrance-mobilites.fr/api/explore/v2.1/catalog/datasets/positionnement-dans-la-rame/exports/csv",
		FileType: "csv",
	},
	{
		Name:     "bikes_parking.csv",
		Url:      "https://data.iledefrance-mobilites.fr/api/explore/v2.1/catalog/datasets/stationnement-velo-en-ile-de-france/exports/csv",
		FileType: "csv",
	},
	{
		Name:     "lines.csv",
		Url:      "https://data.iledefrance-mobilites.fr/api/explore/v2.1/catalog/datasets/referentiel-des-lignes/exports/csv",
		FileType: "csv",
	},
	{
		Name:     "ile-de-france-latest.osm.pbf",
		Url:      "https://download.geofabrik.de/europe/france/ile-de-france-latest.osm.pbf",
		FileType: "pbf",
		Path:     "data/osm/ile-de-france-latest.osm.pbf",
	},
}

var requiredGTFSFiles = map[string]bool{
	"stops.txt":          true,
	"routes.txt":         true,
	"trips.txt":          true,
	"transfers.txt":      true,
	"stop_times.txt":     true,
	"calendar.txt":       true,
	"calendar_dates.txt": true,
	"shapes.txt":         true,
}

var downloadHTTPClient = &http.Client{
	Timeout: 15 * time.Minute,
	Transport: &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ResponseHeaderTimeout: 45 * time.Second,
	},
}

func RunFetchData() {
	main()
}

func main() {
	totalStart := time.Now()
	prevGCPercent := debug.SetGCPercent(15)
	defer debug.SetGCPercent(prevGCPercent)

	cgroupLim, softLim := utils.ConfigureRuntimeMemoryLimit(0.72)
	if cgroupLim > 0 {
		fmt.Printf("[dataget] Container RAM limit: %s -> Go soft memory limit: %s (GOGC=15)\n",
			utils.FormatBytes(cgroupLim), utils.FormatBytes(softLim))
	} else {
		fmt.Println("[dataget] Starting data preparation (GOGC=15)")
	}

	skipFetch := slices.Contains(os.Args[1:], "--skip-fetch")
	forceRebuild := slices.Contains(os.Args[1:], "--force")
	if skipFetch {
		fmt.Println("[dataget] --skip-fetch set: reusing existing data/raw files")
	}

	const processedCacheMaxAge = 24 * time.Hour
	processedCached := !forceRebuild && !skipFetch &&
		isProcessedCacheFresh("data/processed/network.bin", "OMAPNET2", processedCacheMaxAge) &&
		isProcessedCacheFresh("data/processed/extra.bin", "OMAPEXT2", processedCacheMaxAge)

	var pbfEntry *struct {
		Name     string
		Url      string
		FileType string
		Path     string
	}
	for i := range DataUrls {
		if DataUrls[i].FileType == "pbf" {
			pbfEntry = &DataUrls[i]
			break
		}
	}

	if processedCached {
		fmt.Println("[dataget] Skipping GTFS/CSV download and network/extra rebuild (cached < 24h; pass --force to rebuild)")
	} else {
		if !skipFetch {
			var rawSources []int
			for i := range DataUrls {
				if DataUrls[i].FileType == "pbf" {
					continue
				}
				rawSources = append(rawSources, i)
			}

			for stepIdx, idx := range rawSources {
				d := DataUrls[idx]
				if d.Name == "" || d.Url == "" {
					continue
				}
				destPath := fmt.Sprintf("data/raw/%s", d.Name)
				if d.Path != "" {
					destPath = d.Path
				}

				fmt.Printf("[dataget %d/%d] Downloading %s...\n", stepIdx+1, len(rawSources), d.Name)
				body, contentLen, err := fetchData(d.Url)
				if err != nil {
					fmt.Fprintf(os.Stderr, "[dataget] error fetching %s: %v\n", d.Name, err)
					os.Exit(1)
				}
				if contentLen > 0 {
					fmt.Printf("  - Connected: %s to download\n", utils.FormatBytes(contentLen))
				} else {
					fmt.Println("  - Connected: streaming (unknown size)")
				}

				dlBar := utils.NewProgressBar("download", contentLen, utils.ProgressUnitBytes)
				tracked := &utils.ProgressReader{R: body, Bar: dlBar}

				switch d.FileType {
				case "zip":
					err = saveAndExtractZip(tracked, "data/raw", dlBar)
				default:
					err = saveData(tracked, destPath)
					dlBar.Finish()
				}
				_ = body.Close()
				if err != nil {
					fmt.Fprintf(os.Stderr, "[dataget] error saving %s: %v\n", d.Name, err)
					os.Exit(1)
				}
			}
		}

		fmt.Println("[dataget] Building data/processed/network.bin...")
		netStart := time.Now()
		if err := buildAndSaveNetwork("data/raw", "data/processed/network.bin", !skipFetch); err != nil {
			fmt.Fprintf(os.Stderr, "[dataget] error building network.bin: %v\n", err)
			os.Exit(1)
		}
		runtime.GC()
		debug.FreeOSMemory()
		fmt.Printf("[dataget] network.bin ready in %s (%s)\n",
			time.Since(netStart).Round(100*time.Millisecond), utils.FormatMemorySummary())

		fmt.Println("[dataget] Building data/processed/extra.bin...")
		extraStart := time.Now()
		if err := buildAndSaveExtra("data/raw", "data/processed/extra.bin", !skipFetch); err != nil {
			fmt.Fprintf(os.Stderr, "[dataget] error building extra.bin: %v\n", err)
			os.Exit(1)
		}
		runtime.GC()
		debug.FreeOSMemory()
		fmt.Printf("[dataget] extra.bin ready in %s (%s)\n",
			time.Since(extraStart).Round(100*time.Millisecond), utils.FormatMemorySummary())

		if !skipFetch {
			_ = os.RemoveAll("data/raw")
		}
	}

	if !skipFetch && pbfEntry != nil {
		pbfPath := pbfEntry.Path
		if pbfPath == "" {
			pbfPath = fmt.Sprintf("data/raw/%s", pbfEntry.Name)
		}
		if info, err := os.Stat(pbfPath); err == nil && info.Size() > 0 && time.Since(info.ModTime()) < 7*24*time.Hour {
			fmt.Printf("[dataget] Skipping %s (already cached, age %s < 7d, size %s)\n",
				pbfEntry.Name, time.Since(info.ModTime()).Round(time.Minute), utils.FormatBytes(info.Size()))
		} else {
			fmt.Printf("[dataget] Downloading %s...\n", pbfEntry.Name)
			body, contentLen, err := fetchData(pbfEntry.Url)
			if err != nil {
				fmt.Fprintf(os.Stderr, "[dataget] error fetching %s: %v\n", pbfEntry.Name, err)
				os.Exit(1)
			}
			if contentLen > 0 {
				fmt.Printf("  - Connected: %s to download\n", utils.FormatBytes(contentLen))
			} else {
				fmt.Println("  - Connected: streaming (unknown size)")
			}
			dlBar := utils.NewProgressBar("download", contentLen, utils.ProgressUnitBytes)
			err = saveData(&utils.ProgressReader{R: body, Bar: dlBar}, pbfPath)
			dlBar.Finish()
			_ = body.Close()
			if err != nil {
				fmt.Fprintf(os.Stderr, "[dataget] error saving %s: %v\n", pbfEntry.Name, err)
				os.Exit(1)
			}
		}
	}

	fmt.Printf("[dataget] Completed all steps in %s (%s)\n",
		time.Since(totalStart).Round(100*time.Millisecond), utils.FormatMemorySummary())
}

func isProcessedCacheFresh(path, expectedMagic string, maxAge time.Duration) bool {
	info, err := os.Stat(path)
	if err != nil || info.Size() <= 1024 || time.Since(info.ModTime()) >= maxAge {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	magic := make([]byte, len(expectedMagic))
	if _, err := io.ReadFull(f, magic); err != nil {
		return false
	}
	return string(magic) == expectedMagic
}

func buildAndSaveNetwork(rawDir, outPath string, cleanupConsumed bool) error {
	internPool := make(map[string]string, 65536)
	intern := func(s string) string {
		if s == "" {
			return ""
		}
		if v, ok := internPool[s]; ok {
			return v
		}
		internPool[s] = s
		return s
	}

	removeIfCleanup := func(names ...string) {
		if !cleanupConsumed {
			return
		}
		for _, n := range names {
			_ = os.Remove(filepath.Join(rawDir, n))
		}
	}

	stopsFile, err := readFile(filepath.Join(rawDir, "stops.txt"))
	if err != nil {
		return err
	}
	stops, err := parseCSV[types.Stop](',', stopsFile)
	stopsFile.Close()
	if err != nil {
		return err
	}
	for i := range stops {
		stops[i].SID = intern(stops[i].SID)
		stops[i].ZoneId = intern(stops[i].ZoneId)
		stops[i].ParentStation = intern(stops[i].ParentStation)
	}
	removeIfCleanup("stops.txt")
	fmt.Printf("  - stops.txt: %s stops\n", utils.FormatCount(int64(len(stops))))

	routesFile, err := readFile(filepath.Join(rawDir, "routes.txt"))
	if err != nil {
		return err
	}
	routes, err := parseCSV[types.Route](',', routesFile)
	routesFile.Close()
	if err != nil {
		return err
	}
	removeIfCleanup("routes.txt")

	linesPath := filepath.Join(rawDir, "lines.csv")
	if _, statErr := os.Stat(linesPath); os.IsNotExist(statErr) {
		linesPath = filepath.Join(rawDir, "referentiel-des-lignes.csv")
	}
	if linesFile, err := readFile(linesPath); err == nil {
		if lines, err := parseCSV[types.LineReferentiel](';', linesFile); err == nil {
			utils.EnrichRoutesWithPictos(routes, lines)
		}
		linesFile.Close()
	}
	removeIfCleanup("lines.csv", "referentiel-des-lignes.csv")
	utils.EnrichRoutesWithVehicles(routes)
	for i := range routes {
		r := &routes[i]
		r.RID = intern(r.RID)
		r.AgencyID = intern(r.AgencyID)
		r.Color = intern(r.Color)
		r.TColor = intern(r.TColor)
		r.Picto = intern(r.Picto)
		r.VehicleImage = intern(r.VehicleImage)
		r.VehicleCarriage = intern(r.VehicleCarriage)
	}
	fmt.Printf("  - routes.txt: %s routes\n", utils.FormatCount(int64(len(routes))))

	tripsFile, err := readFile(filepath.Join(rawDir, "trips.txt"))
	if err != nil {
		return err
	}
	trips, err := parseTripsFast(tripsFile, intern)
	tripsFile.Close()
	if err != nil {
		return err
	}
	removeIfCleanup("trips.txt")
	fmt.Printf("  - trips.txt: %s trips\n", utils.FormatCount(int64(len(trips))))

	transfersFile, err := readFile(filepath.Join(rawDir, "transfers.txt"))
	if err != nil {
		return err
	}
	transfers, err := parseCSV[types.Transfer](',', transfersFile)
	transfersFile.Close()
	if err != nil {
		return err
	}
	for i := range transfers {
		transfers[i].FromSID = intern(transfers[i].FromSID)
		transfers[i].ToSID = intern(transfers[i].ToSID)
	}
	removeIfCleanup("transfers.txt")
	fmt.Printf("  - transfers.txt: %s transfers\n", utils.FormatCount(int64(len(transfers))))

	parentsFile, err := readFile(filepath.Join(rawDir, "parents_station.csv"))
	if err != nil {
		return err
	}
	parents, err := parseCSV[types.ParentsStation](';', parentsFile)
	parentsFile.Close()
	if err != nil {
		return err
	}
	removeIfCleanup("parents_station.csv")
	fmt.Printf("  - parents_station.csv: %s stations\n", utils.FormatCount(int64(len(parents))))

	posFile, err := readFile(filepath.Join(rawDir, "position_in_train.csv"))
	if err != nil {
		return err
	}
	positions, err := parseCSV[types.PositionInTrain](';', posFile)
	posFile.Close()
	if err != nil {
		return err
	}
	for i := range positions {
		positions[i].FromSID = intern(positions[i].FromSID)
		positions[i].ToSID = intern(positions[i].ToSID)
		positions[i].RID = intern(positions[i].RID)
	}
	removeIfCleanup("position_in_train.csv")

	internPool = nil
	runtime.GC()

	stopTimesFile, err := readFile(filepath.Join(rawDir, "stop_times.txt"))
	if err != nil {
		return err
	}
	stopTimes, extraIDs, err := parseStopTimesCompact(stopTimesFile, trips, stops)
	stopTimesFile.Close()
	if err != nil {
		return err
	}
	
	removeIfCleanup("stop_times.txt")
	fmt.Printf("  - stop_times.txt: %s rows (%d unindexed IDs)\n", utils.FormatCount(int64(len(stopTimes))), len(extraIDs))

	net := types.Network{
		Stops:            stops,
		Routes:           routes,
		Trips:            trips,
		Transfers:        transfers,
		ParentsStations:  parents,
		PositionsInTrain: positions,
	}

	fmt.Println("  - Enriching stations & trip headsigns...")
	utils.EnrichParentsStationsCompact(&net, stopTimes, extraIDs)
	utils.EnrichTripsHeadsignCompact(&net, stopTimes, extraIDs)
	runtime.GC()

	if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
		return err
	}
	tmpPath := outPath + ".tmp"
	outFile, err := os.Create(tmpPath)
	if err != nil {
		return err
	}

	encBar := utils.NewProgressBar("encode network.bin", 0, utils.ProgressUnitBytes)
	bw := bufio.NewWriterSize(&utils.ProgressWriter{W: outFile, Bar: encBar}, 256*1024)
	err = utils.SaveNetworkCompact(bw, &net, stopTimes, extraIDs, true)
	if err == nil {
		err = bw.Flush()
	}
	encBar.Finish()
	closeErr := outFile.Close()
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return closeErr
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if fi, err := os.Stat(outPath); err == nil {
		fmt.Printf("  - Wrote %s (%s)\n", outPath, utils.FormatBytes(fi.Size()))
	}
	return nil
}

func buildAndSaveExtra(rawDir, outPath string, cleanupConsumed bool) error {
	var calendars []types.Calendar
	var calendarDates []types.CalendarDate
	var bikeParkings []types.BikeParking

	if f, err := readFile(filepath.Join(rawDir, "calendar.txt")); err == nil {
		if data, err := parseCSV[types.Calendar](',', f); err == nil {
			calendars = data
		}
		f.Close()
	}

	if f, err := readFile(filepath.Join(rawDir, "calendar_dates.txt")); err == nil {
		if data, err := parseCSV[types.CalendarDate](',', f); err == nil {
			calendarDates = data
		}
		f.Close()
	}

	if f, err := readFile(filepath.Join(rawDir, "bikes_parking.csv")); err == nil {
		if data, err := parseCSV[types.BikeParking](';', f); err == nil {
			bikeParkings = data
		}
		f.Close()
	}

	var shapeIDs []string
	var shapeCounts []uint32
	var shapePoints [][2]float64
	if f, err := readFile(filepath.Join(rawDir, "shapes.txt")); err == nil {
		shapeIDs, shapeCounts, shapePoints, err = parseShapesCompact(f)
		f.Close()
		if err != nil {
			return err
		}
	}

	if cleanupConsumed {
		_ = os.Remove(filepath.Join(rawDir, "calendar.txt"))
		_ = os.Remove(filepath.Join(rawDir, "calendar_dates.txt"))
		_ = os.Remove(filepath.Join(rawDir, "bikes_parking.csv"))
		_ = os.Remove(filepath.Join(rawDir, "shapes.txt"))
	}

	fmt.Printf("  - extra inputs: %s calendars, %s dates, %s bike parkings, %s shapes (%s pts)\n",
		utils.FormatCount(int64(len(calendars))),
		utils.FormatCount(int64(len(calendarDates))),
		utils.FormatCount(int64(len(bikeParkings))),
		utils.FormatCount(int64(len(shapeIDs))),
		utils.FormatCount(int64(len(shapePoints))))

	if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
		return err
	}
	tmpPath := outPath + ".tmp"
	outFile, err := os.Create(tmpPath)
	if err != nil {
		return err
	}

	encBar := utils.NewProgressBar("encode extra.bin", 0, utils.ProgressUnitBytes)
	bw := bufio.NewWriterSize(&utils.ProgressWriter{W: outFile, Bar: encBar}, 256*1024)
	err = utils.SaveExtraCompact(bw, calendars, calendarDates, bikeParkings, shapeIDs, shapeCounts, shapePoints)
	if err == nil {
		err = bw.Flush()
	}
	encBar.Finish()
	closeErr := outFile.Close()
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return closeErr
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if fi, err := os.Stat(outPath); err == nil {
		fmt.Printf("  - Wrote %s (%s)\n", outPath, utils.FormatBytes(fi.Size()))
	}
	return nil
}

func fastSplitCSVLine(line []byte, dst [][]byte) ([][]byte, error) {
	line = bytes.TrimRight(line, "\r\n")
	if bytes.IndexByte(line, '"') >= 0 {
		r := csv.NewReader(bytes.NewReader(line))
		r.LazyQuotes = true
		rec, err := r.Read()
		if err != nil {
			return nil, err
		}
		dst = dst[:0]
		for _, s := range rec {
			dst = append(dst, []byte(s))
		}
		return dst, nil
	}

	dst = dst[:0]
	start := 0
	for i := 0; i < len(line); i++ {
		if line[i] == ',' {
			dst = append(dst, bytes.TrimSpace(line[start:i]))
			start = i + 1
		}
	}
	dst = append(dst, bytes.TrimSpace(line[start:]))
	return dst, nil
}

func parseGTFSTimeBytes(b []byte) (types.GTFSTime, error) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return 0, nil
	}
	var h, m, sec uint32
	var part int
	for _, c := range b {
		if c == ':' {
			part++
			if part > 2 {
				return 0, fmt.Errorf("invalid time format: %s", string(b))
			}
			continue
		}
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("invalid character in time %s: %c", string(b), c)
		}
		digit := uint32(c - '0')
		switch part {
		case 0:
			h = h*10 + digit
		case 1:
			m = m*10 + digit
		case 2:
			sec = sec*10 + digit
		}
	}
	if part != 2 {
		return 0, fmt.Errorf("invalid time format: %s", string(b))
	}
	return types.GTFSTime(h*3600 + m*60 + sec), nil
}

func parseUintBytes(b []byte) (uint64, error) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return 0, nil
	}
	var v uint64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("invalid uint: %s", string(b))
		}
		v = v*10 + uint64(c-'0')
	}
	return v, nil
}

func parseTripsFast(file *os.File, intern func(string) string) ([]types.Trip, error) {
	var fileSize int64
	if fi, err := file.Stat(); err == nil {
		fileSize = fi.Size()
	}
	bar := utils.NewProgressBar("parse trips.txt", fileSize, utils.ProgressUnitBytes)
	defer bar.Finish()

	estRows := 1024
	if fileSize > 0 {
		estRows = max(1024, int(fileSize/85))
	}
	trips := make([]types.Trip, 0, estRows)

	br := bufio.NewReaderSize(&utils.ProgressReader{R: file, Bar: bar}, 256*1024)
	headerLine, err := br.ReadBytes('\n')
	if err != nil && err != io.EOF {
		return nil, err
	}
	headerLine = bytes.TrimPrefix(headerLine, []byte("\ufeff"))
	var cols [][]byte
	cols, err = fastSplitCSVLine(headerLine, cols)
	if err != nil {
		return nil, err
	}

	colRID, colServiceID, colTID, colHeadsign, colSName, colShapeID, colDirID, colWheel, colBikes := -1, -1, -1, -1, -1, -1, -1, -1, -1
	for i, c := range cols {
		switch strings.ToLower(string(c)) {
		case "route_id":
			colRID = i
		case "service_id":
			colServiceID = i
		case "trip_id":
			colTID = i
		case "trip_headsign":
			colHeadsign = i
		case "trip_short_name":
			colSName = i
		case "shape_id":
			colShapeID = i
		case "direction_id":
			colDirID = i
		case "wheelchair_accessible":
			colWheel = i
		case "bikes_allowed":
			colBikes = i
		}
	}

	for {
		line, readErr := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			cols, splitErr := fastSplitCSVLine(line, cols)
			if splitErr != nil {
				return nil, splitErr
			}
			var t types.Trip
			if colRID >= 0 && colRID < len(cols) {
				t.RID = intern(string(cols[colRID]))
			}
			if colServiceID >= 0 && colServiceID < len(cols) {
				t.ServiceID = intern(string(cols[colServiceID]))
			}
			if colTID >= 0 && colTID < len(cols) {
				t.TID = string(cols[colTID])
			}
			if colHeadsign >= 0 && colHeadsign < len(cols) {
				t.Headsign = intern(string(cols[colHeadsign]))
			}
			if colSName >= 0 && colSName < len(cols) {
				t.SName = intern(string(cols[colSName]))
			}
			if colShapeID >= 0 && colShapeID < len(cols) {
				t.ShapeID = intern(string(cols[colShapeID]))
			}
			if colDirID >= 0 && colDirID < len(cols) && len(cols[colDirID]) > 0 {
				if v, pErr := parseUintBytes(cols[colDirID]); pErr == nil {
					t.DirID = uint8(v)
				}
			}
			if colWheel >= 0 && colWheel < len(cols) && len(cols[colWheel]) > 0 {
				if v, pErr := parseUintBytes(cols[colWheel]); pErr == nil {
					t.WheelChair = types.Accessibility(v)
				}
			}
			if colBikes >= 0 && colBikes < len(cols) && len(cols[colBikes]) > 0 {
				if v, pErr := parseUintBytes(cols[colBikes]); pErr == nil {
					t.BikesAllowed = types.Accessibility(v)
				}
			}
			trips = append(trips, t)
		}
		if readErr == io.EOF {
			return trips, nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}

func parseStopTimesCompact(file *os.File, trips []types.Trip, stops []types.Stop) ([]utils.CompactStopTime, []string, error) {
	var fileSize int64
	if fi, err := file.Stat(); err == nil {
		fileSize = fi.Size()
	}
	bar := utils.NewProgressBar("parse stop_times.txt", fileSize, utils.ProgressUnitBytes)
	defer bar.Finish()

	tripIdxByID := make(map[string]int32, len(trips))
	for i := range trips {
		tripIdxByID[trips[i].TID] = int32(i)
	}
	stopIdxByID := make(map[string]int32, len(stops))
	for i := range stops {
		stopIdxByID[stops[i].SID] = int32(i)
	}

	var extraIDs []string
	extraIdxByID := make(map[string]int32)
	resolveID := func(primary map[string]int32, b []byte) int32 {
		if len(b) == 0 {
			return -1
		}
		if idx, ok := primary[string(b)]; ok {
			return idx
		}
		if idx, ok := extraIdxByID[string(b)]; ok {
			return idx
		}
		s := string(b)
		extraIDs = append(extraIDs, s)
		negIdx := -int32(len(extraIDs))
		extraIdxByID[s] = negIdx
		return negIdx
	}

	estRows := 4096
	if fileSize > 0 {
		estRows = max(4096, int(fileSize/62))
	}
	stopTimes := make([]utils.CompactStopTime, 0, estRows)

	br := bufio.NewReaderSize(&utils.ProgressReader{R: file, Bar: bar}, 256*1024)
	headerLine, err := br.ReadBytes('\n')
	if err != nil && err != io.EOF {
		return nil, nil, err
	}
	headerLine = bytes.TrimPrefix(headerLine, []byte("\ufeff"))
	var cols [][]byte
	cols, err = fastSplitCSVLine(headerLine, cols)
	if err != nil {
		return nil, nil, err
	}

	colTID, colSID, colArr, colDep, colSeq := -1, -1, -1, -1, -1
	for i, c := range cols {
		switch strings.ToLower(string(c)) {
		case "trip_id":
			colTID = i
		case "stop_id":
			colSID = i
		case "arrival_time":
			colArr = i
		case "departure_time":
			colDep = i
		case "stop_sequence":
			colSeq = i
		}
	}

	for {
		line, readErr := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			cols, splitErr := fastSplitCSVLine(line, cols)
			if splitErr != nil {
				return nil, nil, splitErr
			}

			var st utils.CompactStopTime
			if colTID >= 0 && colTID < len(cols) {
				st.TripIdx = resolveID(tripIdxByID, cols[colTID])
			}
			if colSID >= 0 && colSID < len(cols) {
				st.StopIdx = resolveID(stopIdxByID, cols[colSID])
			}
			if colArr >= 0 && colArr < len(cols) {
				t, tErr := parseGTFSTimeBytes(cols[colArr])
				if tErr != nil {
					return nil, nil, tErr
				}
				st.ATime = uint32(t)
			}
			if colDep >= 0 && colDep < len(cols) {
				t, tErr := parseGTFSTimeBytes(cols[colDep])
				if tErr != nil {
					return nil, nil, tErr
				}
				st.DTime = uint32(t)
			}
			if colSeq >= 0 && colSeq < len(cols) {
				seq, sErr := parseUintBytes(cols[colSeq])
				if sErr != nil {
					return nil, nil, sErr
				}
				st.Seq = uint16(seq)
			}
			stopTimes = append(stopTimes, st)
		}
		if readErr == io.EOF {
			return stopTimes, extraIDs, nil
		}
		if readErr != nil {
			return nil, nil, readErr
		}
	}
}

func parseShapesCompact(file *os.File) ([]string, []uint32, [][2]float64, error) {
	var fileSize int64
	if fi, err := file.Stat(); err == nil {
		fileSize = fi.Size()
	}
	bar := utils.NewProgressBar("parse shapes.txt", fileSize, utils.ProgressUnitBytes)
	defer bar.Finish()

	br := bufio.NewReaderSize(&utils.ProgressReader{R: file, Bar: bar}, 256*1024)
	headerLine, err := br.ReadBytes('\n')
	if err != nil && err != io.EOF {
		return nil, nil, nil, err
	}
	headerLine = bytes.TrimPrefix(headerLine, []byte("\ufeff"))
	var cols [][]byte
	cols, err = fastSplitCSVLine(headerLine, cols)
	if err != nil {
		return nil, nil, nil, err
	}

	colID, colLat, colLon := -1, -1, -1
	for i, c := range cols {
		switch strings.ToLower(string(c)) {
		case "shape_id":
			colID = i
		case "shape_pt_lat":
			colLat = i
		case "shape_pt_lon":
			colLon = i
		}
	}
	if colID < 0 || colLat < 0 || colLon < 0 {
		return nil, nil, nil, fmt.Errorf("missing shape columns in shapes.txt")
	}

	shapeIdxByID := make(map[string]int, 16384)
	var shapeIDs []string
	var grouped [][][2]float64
	totalPts := 0

	for {
		line, readErr := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			cols, splitErr := fastSplitCSVLine(line, cols)
			if splitErr != nil {
				return nil, nil, nil, splitErr
			}
			if colID < len(cols) && colLat < len(cols) && colLon < len(cols) {
				idBytes := cols[colID]
				if len(idBytes) > 0 {
					lat, latErr := strconv.ParseFloat(string(cols[colLat]), 64)
					if latErr != nil {
						return nil, nil, nil, latErr
					}
					lon, lonErr := strconv.ParseFloat(string(cols[colLon]), 64)
					if lonErr != nil {
						return nil, nil, nil, lonErr
					}
					idx, ok := shapeIdxByID[string(idBytes)]
					if !ok {
						sid := string(idBytes)
						idx = len(shapeIDs)
						shapeIdxByID[sid] = idx
						shapeIDs = append(shapeIDs, sid)
						grouped = append(grouped, nil)
					}
					grouped[idx] = append(grouped[idx], [2]float64{lat, lon})
					totalPts++
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, nil, nil, readErr
		}
	}

	shapeIdxByID = nil
	shapeCounts := make([]uint32, len(shapeIDs))
	shapePoints := make([][2]float64, 0, totalPts)
	for i, pts := range grouped {
		shapeCounts[i] = uint32(len(pts))
		shapePoints = append(shapePoints, pts...)
		grouped[i] = nil
	}
	return shapeIDs, shapeCounts, shapePoints, nil
}

func parseCSV[T any](separator rune, data io.Reader) ([]T, error) {
	reader := csv.NewReader(data)
	reader.Comma = separator
	reader.TrimLeadingSpace = true
	reader.LazyQuotes = true
	reader.ReuseRecord = true

	headers, err := reader.Read()
	if err != nil {
		return nil, err
	}
	if len(headers) > 0 {
		headers[0] = strings.TrimPrefix(headers[0], "\ufeff")
	}

	result := make([]T, 0)
	typeOfT := reflect.TypeFor[T]()
	valueType := typeOfT
	if valueType.Kind() == reflect.Pointer {
		valueType = valueType.Elem()
	}
	fields := make([]int, len(headers))
	for i, header := range headers {
		fields[i] = -1
		for j := 0; j < valueType.NumField(); j++ {
			field := valueType.Field(j)
			csvTag := strings.Split(field.Tag.Get("csv"), ",")[0]
			matched := false
			if csvTag != "" && csvTag != "-" {
				for _, candidate := range strings.Split(csvTag, "|") {
					if strings.EqualFold(strings.TrimSpace(candidate), header) {
						fields[i] = j
						matched = true
						break
					}
				}
			}
			if matched {
				break
			}
			if strings.EqualFold(field.Name, strings.ReplaceAll(header, "_", "")) ||
				strings.EqualFold(field.Name, header) {
				fields[i] = j
				break
			}
		}
	}

	geoPointCol := -1
	for i, header := range headers {
		clean := strings.ToLower(strings.TrimSpace(header))
		if clean == "geo_point_2d" || clean == "geo_point" || clean == "geopoint" {
			geoPointCol = i
			break
		}
	}
	latFieldIdx := -1
	lonFieldIdx := -1
	for j := 0; j < valueType.NumField(); j++ {
		name := strings.ToLower(valueType.Field(j).Name)
		if name == "lat" || name == "latitude" {
			latFieldIdx = j
		} else if name == "lon" || name == "long" || name == "longitude" {
			lonFieldIdx = j
		}
	}

	for {
		record, readErr := reader.Read()
		if readErr == io.EOF {
			return result, nil
		}
		if readErr != nil {
			return nil, readErr
		}
		value := reflect.New(valueType).Elem()

		if geoPointCol >= 0 && geoPointCol < len(record) && latFieldIdx >= 0 && lonFieldIdx >= 0 {
			if lat, lon, err := types.ParseBikeParkingCoords(record[geoPointCol]); err == nil {
				value.Field(latFieldIdx).SetFloat(lat)
				value.Field(lonFieldIdx).SetFloat(lon)
			}
		}

		for i, text := range record {
			if i >= len(fields) || fields[i] < 0 {
				continue
			}
			field := value.Field(fields[i])
			if !field.CanSet() {
				continue
			}
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}

			if field.Type() == reflect.TypeFor[types.ParentType]() {
				field.SetUint(uint64(types.ParseParentType(text)))
				continue
			}
			if field.Type() == reflect.TypeFor[types.GTFSTime]() {
				gtfsTime, parseErr := types.ParseGTFSTime(text)
				if parseErr != nil {
					return nil, parseErr
				}
				field.SetUint(uint64(gtfsTime))
				continue
			}
			if field.Type() == reflect.TypeFor[types.TrainPosition]() {
				field.SetUint(uint64(types.ParseTrainPosition(text)))
				continue
			}

			switch field.Kind() {
			case reflect.String:
				field.SetString(text)
			case reflect.Float32, reflect.Float64:
				val, convertErr := strconv.ParseFloat(text, field.Type().Bits())
				if convertErr != nil {
					return nil, convertErr
				}
				field.SetFloat(val)
			case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
				val, convertErr := strconv.ParseInt(text, 10, field.Type().Bits())
				if convertErr != nil {
					return nil, convertErr
				}
				field.SetInt(val)
			case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
				val, convertErr := strconv.ParseUint(text, 10, field.Type().Bits())
				if convertErr != nil {
					return nil, convertErr
				}
				field.SetUint(val)
			case reflect.Bool:
				val, convertErr := strconv.ParseBool(text)
				if convertErr != nil {
					field.SetBool(types.ParseBikeParkingAccess(text))
					continue
				}
				field.SetBool(val)
			}
		}
		result = append(result, value.Interface().(T))
	}
}

func readFile(path string) (*os.File, error) {
	return os.Open(path)
}

func fetchData(url string) (io.ReadCloser, int64, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, -1, err
	}
	req.Header.Set("User-Agent", "octara-maps-dataget/1.0")
	resp, err := downloadHTTPClient.Do(req)
	if err != nil {
		return nil, -1, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_ = resp.Body.Close()
		return nil, -1, fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
	}
	return resp.Body, resp.ContentLength, nil
}

func saveData(data io.Reader, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmpPath := path + ".tmp"
	file, err := os.Create(tmpPath)
	if err != nil {
		return err
	}

	bw := bufio.NewWriterSize(file, 256*1024)
	if _, err = io.Copy(bw, data); err != nil {
		file.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := bw.Flush(); err != nil {
		file.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, path)
}

func saveAndExtractZip(data io.Reader, path string, dlBar *utils.ProgressBar) error {
	if err := os.MkdirAll(path, 0755); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(path, "octara-gtfs-*.zip")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)
	defer tmpFile.Close()

	bw := bufio.NewWriterSize(tmpFile, 256*1024)
	size, err := io.Copy(bw, data)
	if err == nil {
		err = bw.Flush()
	}
	if dlBar != nil {
		dlBar.Finish()
	}
	if err != nil {
		return err
	}
	if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
		return err
	}

	reader, err := zip.NewReader(tmpFile, size)
	if err != nil {
		return err
	}

	root, err := filepath.Abs(path)
	if err != nil {
		return err
	}

	var totalExtractBytes int64
	neededCount := 0
	for _, entry := range reader.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		if requiredGTFSFiles[filepath.Base(entry.Name)] {
			totalExtractBytes += int64(entry.UncompressedSize64)
			neededCount++
		}
	}

	fmt.Printf("  - Extracting %d/%d GTFS files (skipping %d unused files)...\n",
		neededCount, len(reader.File), len(reader.File)-neededCount)
	extBar := utils.NewProgressBar("extract gtfs", totalExtractBytes, utils.ProgressUnitBytes)
	defer extBar.Finish()

	buf := make([]byte, 256*1024)
	for _, entry := range reader.File {
		if entry.FileInfo().IsDir() || !requiredGTFSFiles[filepath.Base(entry.Name)] {
			continue
		}
		destination := filepath.Join(root, filepath.Clean(entry.Name))
		if destination != root && !strings.HasPrefix(destination, root+string(os.PathSeparator)) {
			return fmt.Errorf("invalid ZIP entry path: %s", entry.Name)
		}

		if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
			return err
		}

		input, err := entry.Open()
		if err != nil {
			return err
		}
		output, err := os.Create(destination)
		if err != nil {
			input.Close()
			return err
		}
		outBuf := bufio.NewWriterSize(output, 256*1024)
		_, copyErr := io.CopyBuffer(outBuf, &utils.ProgressReader{R: input, Bar: extBar}, buf)
		flushErr := outBuf.Flush()
		inputErr := input.Close()
		outputErr := output.Close()
		if copyErr != nil {
			return copyErr
		}
		if flushErr != nil {
			return flushErr
		}
		if inputErr != nil {
			return inputErr
		}
		if outputErr != nil {
			return outputErr
		}
	}

	return nil
}
