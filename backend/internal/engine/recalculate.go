package engine

import (
	"cmp"
	"fmt"
	"maps/backend/internal/types"
	"maps/backend/internal/utils"
	"slices"
	"sort"
	"strings"
	"time"
)

type RecalculateTripRequest struct {
	Trip              types.ParsedTrip `json:"trip"`
	ActiveLegIndex    int              `json:"active_leg_index"`
	CurrentTime       *time.Time       `json:"current_time,omitempty"`
	CurrentLat        *float64         `json:"current_lat,omitempty"`
	CurrentLon        *float64         `json:"current_lon,omitempty"`
	SpeedMps          *float64         `json:"speed_mps,omitempty"`
	ActiveStopPos     *int             `json:"active_stop_position,omitempty"`
	IsAtStop          bool             `json:"is_at_stop,omitempty"`
	HasBoarded        bool             `json:"has_boarded,omitempty"`
	ObservedStopPos   *int             `json:"observed_stop_position,omitempty"`
	ObservedTime      *time.Time       `json:"observed_time,omitempty"`
	ForceSnapToNow    bool             `json:"force_snap_to_now,omitempty"`
	MissedTripIndices []uint32         `json:"missed_trip_indices,omitempty"`
}

type RecalculateTripResponse struct {
	Updated           bool              `json:"updated"`
	Trip              *types.ParsedTrip `json:"trip,omitempty"`
	NoService         bool              `json:"no_service,omitempty"`
	NoServiceLegIndex int               `json:"no_service_leg_index,omitempty"`
	NoServiceMessage  string            `json:"no_service_message,omitempty"`
	ShiftSec          int               `json:"shift_sec,omitempty"`
	Reason            string            `json:"reason,omitempty"`
}

const (
	defaultMinTransferSec = 120
	walkSpeedKmh          = 4.8
	bikeSpeedKmh          = 15.0
)

type tripChainCandidate struct {
	tripIndex   uint32
	chain       []RealtimeSchedule
	depPlatform string
	arrPlatform string
	isLongTrain *bool
	refSec      uint32
	depSec      uint32
	arrSec      uint32
}

func resolveRecalcBaseDate(trip types.ParsedTrip, nowParis time.Time) (time.Time, uint32) {
	y, m, d := nowParis.Date()
	baseDate := time.Date(y, m, d, 0, 0, 0, 0, parisLoc)
	if !trip.DepartureTime.IsZero() {
		depParis := trip.DepartureTime.In(parisLoc)
		depDay := time.Date(depParis.Year(), depParis.Month(), depParis.Day(), 0, 0, 0, 0, parisLoc)
		diff := nowParis.Sub(depDay)
		if diff >= 0 && diff < 30*time.Hour {
			baseDate = depDay
		}
	}
	return baseDate, timeToSecFromBase(nowParis, baseDate)
}

func timeToSecFromBase(t time.Time, baseDate time.Time) uint32 {
	if t.IsZero() {
		return 0
	}
	s := int(t.In(parisLoc).Sub(baseDate).Seconds())
	if s < 0 {
		return 0
	}
	return uint32(s)
}

func cloneParsedTrip(src types.ParsedTrip) types.ParsedTrip {
	out := src
	if len(src.Legs) > 0 {
		out.Legs = make([]types.TripLeg, len(src.Legs))
		for i, leg := range src.Legs {
			out.Legs[i] = cloneTripLeg(leg)
		}
	}
	return out
}

func cloneTripLeg(src types.TripLeg) types.TripLeg {
	out := src
	if src.Route != nil {
		rCopy := *src.Route
		out.Route = &rCopy
	}
	if src.ScheduledDepartureTime != nil {
		t := *src.ScheduledDepartureTime
		out.ScheduledDepartureTime = &t
	}
	if src.ScheduledArrivalTime != nil {
		t := *src.ScheduledArrivalTime
		out.ScheduledArrivalTime = &t
	}
	if src.IsLongTrain != nil {
		v := *src.IsLongTrain
		out.IsLongTrain = &v
	}
	if len(src.IntermediateStops) > 0 {
		out.IntermediateStops = make([]types.IntermediateStop, len(src.IntermediateStops))
		for i, st := range src.IntermediateStops {
			stCopy := st
			if st.ScheduledArrivalTime != nil {
				t := *st.ScheduledArrivalTime
				stCopy.ScheduledArrivalTime = &t
			}
			if st.ScheduledDepartureTime != nil {
				t := *st.ScheduledDepartureTime
				stCopy.ScheduledDepartureTime = &t
			}
			out.IntermediateStops[i] = stCopy
		}
	}
	if len(src.Coordinates) > 0 {
		out.Coordinates = make([][2]float64, len(src.Coordinates))
		copy(out.Coordinates, src.Coordinates)
	}
	return out
}

func (e *Engine) stopCandidates(sid string) []string {
	clean := utils.IdRemoveIDFMPrefix(sid)
	seen := make(map[string]bool, 4)
	var out []string
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	add(sid)
	add(clean)
	if e != nil && e.childrenByParent != nil {
		for _, ch := range e.childrenByParent[clean] {
			add(ch)
		}
	}
	if e != nil {
		if p, ok := e.SearchParentsStopById(clean); ok {
			for _, ch := range p.ChildrenStops {
				add(ch)
			}
		}
	}
	return out
}

func (e *Engine) findTransitHopEdge(fromSID, toSID, cleanRID string) (*types.Edge, bool) {
	if e == nil || cleanRID == "" {
		return nil, false
	}
	cleanTo := utils.IdRemoveIDFMPrefix(toSID)
	toSet := make(map[string]bool, 4)
	for _, c := range e.stopCandidates(toSID) {
		toSet[utils.IdRemoveIDFMPrefix(c)] = true
	}
	toSet[cleanTo] = true

	for _, strict := range []bool{true, false} {
		for _, candFrom := range e.stopCandidates(fromSID) {
			edges := e.GetEdgesForStop(candFrom)
			for i := range edges {
				ed := &edges[i]
				if ed.RID == "" || utils.IdRemoveIDFMPrefix(ed.RID) != cleanRID {
					continue
				}
				edToClean := utils.IdRemoveIDFMPrefix(ed.ToSID)
				if strict {
					if edToClean == cleanTo {
						return ed, true
					}
				} else if toSet[edToClean] {
					return ed, true
				}
			}
		}
	}
	return nil, false
}

func (e *Engine) collectTransitLegEdges(leg types.TripLeg) ([]*types.Edge, bool) {
	if leg.Route == nil || leg.Route.RID == "" {
		return nil, false
	}
	cleanRID := utils.IdRemoveIDFMPrefix(leg.Route.RID)
	stopSeq := make([]string, 0, 2+len(leg.IntermediateStops))
	stopSeq = append(stopSeq, leg.FromSID)
	for _, st := range leg.IntermediateStops {
		stopSeq = append(stopSeq, st.SID)
	}
	stopSeq = append(stopSeq, leg.ToSID)
	if len(stopSeq) < 2 {
		return nil, false
	}

	edges := make([]*types.Edge, 0, len(stopSeq)-1)
	for i := 0; i < len(stopSeq)-1; i++ {
		ed, ok := e.findTransitHopEdge(stopSeq[i], stopSeq[i+1], cleanRID)
		if !ok {
			return nil, false
		}
		edges = append(edges, ed)
	}
	return edges, true
}

func (e *Engine) resolveTripOnEdge(edge *types.Edge, tripIndex uint32, activeServices []bool, ad *ActiveDelays) (RealtimeSchedule, string, string, bool) {
	if edge == nil || tripIndex == 0 {
		return RealtimeSchedule{}, "", "", false
	}
	for i := range edge.Schedules {
		s := edge.Schedules[i]
		if s.TripIndex != tripIndex {
			continue
		}
		if len(activeServices) > 0 && (int(s.ServiceID) >= len(activeServices) || !activeServices[s.ServiceID]) {
			return RealtimeSchedule{}, "", "", false
		}
		realDep, realArr, depDelay, arrDelay, depPlat, arrPlat, isLongTrain, cancelled := ad.ResolveSchedulePlatforms(edge.RID, edge.FromSID, edge.ToSID, s)
		if cancelled {
			return RealtimeSchedule{}, "", "", false
		}
		return RealtimeSchedule{
			Sched:       s,
			RealDep:     realDep,
			RealArr:     realArr,
			DepDelaySec: depDelay,
			ArrDelaySec: arrDelay,
			Platform:    depPlat,
			IsLongTrain: isLongTrain,
		}, depPlat, arrPlat, true
	}
	return RealtimeSchedule{}, "", "", false
}

func (e *Engine) buildLegChainForTrip(edges []*types.Edge, tripIndex uint32, activeServices []bool, ad *ActiveDelays) (tripChainCandidate, bool) {
	if len(edges) == 0 || tripIndex == 0 {
		return tripChainCandidate{}, false
	}
	chain := make([]RealtimeSchedule, len(edges))
	var depPlat, arrPlat string
	var isLongTrain *bool

	for h, ed := range edges {
		rs, dPlat, aPlat, ok := e.resolveTripOnEdge(ed, tripIndex, activeServices, ad)
		if !ok {
			return tripChainCandidate{}, false
		}
		if h > 0 && rs.RealDep < chain[h-1].RealArr {
			ride := uint32(0)
			if rs.RealArr > rs.RealDep {
				ride = rs.RealArr - rs.RealDep
			} else if rs.Sched.Arr > rs.Sched.Dep {
				ride = rs.Sched.Arr - rs.Sched.Dep
			}
			rs.RealDep = chain[h-1].RealArr
			if rs.RealArr < rs.RealDep {
				rs.RealArr = rs.RealDep + ride
			}
			rs.DepDelaySec = int(rs.RealDep) - int(rs.Sched.Dep)
			rs.ArrDelaySec = int(rs.RealArr) - int(rs.Sched.Arr)
		}
		chain[h] = rs
		if h == 0 {
			depPlat = dPlat
		}
		if h == len(edges)-1 {
			arrPlat = aPlat
		}
		if isLongTrain == nil && rs.IsLongTrain != nil {
			isLongTrain = rs.IsLongTrain
		}
	}

	return tripChainCandidate{
		tripIndex:   tripIndex,
		chain:       chain,
		depPlatform: depPlat,
		arrPlatform: arrPlat,
		isLongTrain: isLongTrain,
		depSec:      chain[0].RealDep,
		arrSec:      chain[len(chain)-1].RealArr,
	}, true
}

func (e *Engine) enrichTrainChainWithStopMonitoring(
	cand *tripChainCandidate,
	leg types.TripLeg,
	baseDate time.Time,
	isTrain bool,
) bool {
	if !isTrain || cand == nil || len(cand.chain) == 0 || leg.Route == nil {
		return true
	}
	first := cand.chain[0]
	last := cand.chain[len(cand.chain)-1]
	schedDep := baseDate.Add(time.Duration(first.Sched.Dep) * time.Second)
	schedArr := baseDate.Add(time.Duration(last.Sched.Arr) * time.Second)

	live := e.ResolveLegLive(LegLiveQuery{
		RID:       leg.Route.RID,
		FromSID:   leg.FromSID,
		ToSID:     leg.ToSID,
		TripIndex: cand.tripIndex,
		SchedDep:  schedDep,
		SchedArr:  schedArr,
		Headsign:  leg.Headsign,
	})
	if live.Cancelled {
		return false
	}
	if !live.Found {
		return true
	}

	if live.DeparturePlatform != "" {
		cand.depPlatform = live.DeparturePlatform
	}
	if live.ArrivalPlatform != "" {
		cand.arrPlatform = live.ArrivalPlatform
	}
	if live.IsLongTrain != nil {
		cand.isLongTrain = live.IsLongTrain
	}

	if live.RealDep != nil {
		newDep := timeToSecFromBase(*live.RealDep, baseDate)
		if newDep > 0 {
			delta := int(newDep) - int(cand.chain[0].RealDep)
			cand.chain[0].RealDep = newDep
			cand.chain[0].DepDelaySec = live.DepDelaySec
			cand.depSec = newDep
			if len(cand.chain) > 1 && delta != 0 {
				for h := 0; h < len(cand.chain); h++ {
					if h > 0 {
						cand.chain[h].RealDep = applyDelayToSec(cand.chain[h].RealDep, delta)
						cand.chain[h].DepDelaySec = int(cand.chain[h].RealDep) - int(cand.chain[h].Sched.Dep)
					}
					if h < len(cand.chain)-1 {
						cand.chain[h].RealArr = applyDelayToSec(cand.chain[h].RealArr, delta)
						cand.chain[h].ArrDelaySec = int(cand.chain[h].RealArr) - int(cand.chain[h].Sched.Arr)
					}
				}
			}
		}
	}
	if live.RealArr != nil {
		newArr := timeToSecFromBase(*live.RealArr, baseDate)
		if newArr > 0 {
			lastIdx := len(cand.chain) - 1
			if newArr < cand.depSec {
				schedRide := uint32(0)
				if last.Sched.Arr > first.Sched.Dep {
					schedRide = last.Sched.Arr - first.Sched.Dep
				}
				newArr = cand.depSec + schedRide
			}
			cand.chain[lastIdx].RealArr = newArr
			cand.chain[lastIdx].ArrDelaySec = int(newArr) - int(cand.chain[lastIdx].Sched.Arr)
			cand.arrSec = newArr
		}
	}
	return true
}

func (e *Engine) lookupMinTransferSec(fromSID, toSID string) int {
	if e == nil || fromSID == "" || toSID == "" {
		return defaultMinTransferSec
	}
	cleanFrom := utils.IdRemoveIDFMPrefix(fromSID)
	cleanTo := utils.IdRemoveIDFMPrefix(toSID)
	best := defaultMinTransferSec
	for _, tr := range e.Net.Transfers {
		if utils.IdRemoveIDFMPrefix(tr.FromSID) == cleanFrom && utils.IdRemoveIDFMPrefix(tr.ToSID) == cleanTo {
			if int(tr.MinTTime) > best {
				best = int(tr.MinTTime)
			}
		}
	}
	return best
}

func (e *Engine) findOnboardTripCandidate(
	leg types.TripLeg,
	edges []*types.Edge,
	req RecalculateTripRequest,
	nowSec uint32,
	baseDate time.Time,
	activeServices []bool,
	ad *ActiveDelays,
	isTrain bool,
) (tripChainCandidate, bool) {
	obsPos := 0
	if req.ObservedStopPos != nil {
		obsPos = *req.ObservedStopPos
	} else if req.ActiveStopPos != nil {
		obsPos = *req.ActiveStopPos
	}
	if obsPos < 0 {
		obsPos = 0
	}
	if obsPos > len(edges) {
		obsPos = len(edges)
	}

	obsSec := nowSec
	if req.ObservedTime != nil && !req.ObservedTime.IsZero() {
		obsSec = timeToSecFromBase(*req.ObservedTime, baseDate)
	}

	scanEdgeIdx := obsPos
	useArr := false
	if scanEdgeIdx >= len(edges) {
		scanEdgeIdx = len(edges) - 1
		useArr = true
	}
	scanEdge := edges[scanEdgeIdx]

	lookback := uint32(0)
	if obsSec > 3600 {
		lookback = obsSec - 3600
	}
	startIdx, _ := slices.BinarySearchFunc(scanEdge.Schedules, lookback, func(s types.DepartureTime, target uint32) int {
		return cmp.Compare(s.Dep, target)
	})

	type scoredCand struct {
		cand  tripChainCandidate
		score int
		diff  int
	}

	seenTrips := make(map[uint32]bool)
	var curScored *scoredCand
	var bestScored *scoredCand

	evaluateTrip := func(tripIdx uint32) {
		if tripIdx == 0 || seenTrips[tripIdx] {
			return
		}
		seenTrips[tripIdx] = true
		cand, ok := e.buildLegChainForTrip(edges, tripIdx, activeServices, ad)
		if !ok {
			return
		}
		var refSec uint32
		if useArr {
			refSec = cand.chain[scanEdgeIdx].RealArr
		} else {
			refSec = cand.chain[scanEdgeIdx].RealDep
		}
		diff := absInt(int(refSec) - int(obsSec))
		if diff > 900 && tripIdx != leg.TripIndex {
			return
		}
		score := diff
		if refSec > obsSec+30 {
			score += 45
		}
		sc := scoredCand{cand: cand, score: score, diff: diff}
		if tripIdx == leg.TripIndex {
			curScored = &sc
		}
		if bestScored == nil || sc.score < bestScored.score {
			copySC := sc
			bestScored = &copySC
		}
	}

	if leg.TripIndex > 0 {
		evaluateTrip(leg.TripIndex)
	}

	maxScanDep := obsSec + 3600
	for i := startIdx; i < len(scanEdge.Schedules); i++ {
		s := scanEdge.Schedules[i]
		if s.Dep > maxScanDep {
			break
		}
		evaluateTrip(s.TripIndex)
	}

	var chosen *tripChainCandidate
	switch {
	case curScored != nil && bestScored != nil && bestScored.cand.tripIndex != curScored.cand.tripIndex:
		threshold := 60
		if obsPos == 0 {
			threshold = 20
		}
		candRef := bestScored.cand.chain[scanEdgeIdx].RealDep
		if useArr {
			candRef = bestScored.cand.chain[scanEdgeIdx].RealArr
		}
		if bestScored.score+threshold < curScored.score && (obsPos == 0 || candRef <= obsSec+60) {
			chosen = &bestScored.cand
		} else {
			chosen = &curScored.cand
		}
	case bestScored != nil:
		chosen = &bestScored.cand
	case curScored != nil:
		chosen = &curScored.cand
	}

	if chosen == nil {
		return tripChainCandidate{}, false
	}

	if !e.enrichTrainChainWithStopMonitoring(chosen, leg, baseDate, isTrain) {
		if bestScored != nil && bestScored.cand.tripIndex != chosen.tripIndex {
			alt := bestScored.cand
			if e.enrichTrainChainWithStopMonitoring(&alt, leg, baseDate, isTrain) {
				chosen = &alt
			} else {
				return tripChainCandidate{}, false
			}
		} else {
			return tripChainCandidate{}, false
		}
	}

	var chosenRef uint32
	if useArr {
		chosenRef = chosen.chain[scanEdgeIdx].RealArr
	} else {
		chosenRef = chosen.chain[scanEdgeIdx].RealDep
	}
	if int(obsSec)-int(chosenRef) > 30 && chosenRef > 0 {
		extraDelay := int(obsSec) - int(chosenRef)
		if useArr {
			chosen.chain[scanEdgeIdx].RealArr = applyDelayToSec(chosen.chain[scanEdgeIdx].RealArr, extraDelay)
			chosen.chain[scanEdgeIdx].ArrDelaySec += extraDelay
		} else {
			for h := scanEdgeIdx; h < len(chosen.chain); h++ {
				chosen.chain[h].RealDep = applyDelayToSec(chosen.chain[h].RealDep, extraDelay)
				chosen.chain[h].DepDelaySec += extraDelay
				chosen.chain[h].RealArr = applyDelayToSec(chosen.chain[h].RealArr, extraDelay)
				chosen.chain[h].ArrDelaySec += extraDelay
			}
		}
		chosen.arrSec = chosen.chain[len(chosen.chain)-1].RealArr
	}

	return *chosen, true
}

func (e *Engine) findBoardingTripCandidate(
	leg types.TripLeg,
	edges []*types.Edge,
	isActiveLeg bool,
	earliestSec uint32,
	nowSec uint32,
	req RecalculateTripRequest,
	baseDate time.Time,
	activeServices []bool,
	ad *ActiveDelays,
	isTrain bool,
) (tripChainCandidate, bool) {
	firstEdge := edges[0]
	fastApproach := req.SpeedMps != nil && *req.SpeedMps >= 3.0

	var lookbackSec uint32
	if isActiveLeg && (req.ForceSnapToNow || fastApproach) {
		lookbackSec = 180
	}

	missedSet := make(map[uint32]bool, len(req.MissedTripIndices))
	if isActiveLeg && !req.HasBoarded {
		for _, m := range req.MissedTripIndices {
			if m > 0 {
				missedSet[m] = true
			}
		}
	}

	minValidDep := int(earliestSec) - int(lookbackSec)
	if minValidDep < 0 {
		minValidDep = 0
	}

	searchStart := uint32(0)
	if earliestSec > 3600 {
		searchStart = earliestSec - 3600
	}
	idx, _ := slices.BinarySearchFunc(firstEdge.Schedules, searchStart, func(s types.DepartureTime, target uint32) int {
		return cmp.Compare(s.Dep, target)
	})

	maxDep := earliestSec + 6*3600
	seenTrips := make(map[uint32]bool)
	var rawCands []tripChainCandidate

	for i := idx; i < len(firstEdge.Schedules); i++ {
		s := firstEdge.Schedules[i]
		if s.Dep > maxDep+3600 {
			break
		}
		if s.TripIndex == 0 || seenTrips[s.TripIndex] || missedSet[s.TripIndex] {
			continue
		}
		if len(activeServices) > 0 && (int(s.ServiceID) >= len(activeServices) || !activeServices[s.ServiceID]) {
			continue
		}
		seenTrips[s.TripIndex] = true

		realDep, _, _, _, _, _, _, cancelled := ad.ResolveSchedulePlatforms(firstEdge.RID, firstEdge.FromSID, firstEdge.ToSID, s)
		if cancelled {
			continue
		}
		if int(realDep) < minValidDep {
			continue
		}
		if isActiveLeg && !req.HasBoarded && !req.ForceSnapToNow && !fastApproach &&
			s.TripIndex == leg.TripIndex && nowSec > realDep+45 {
			continue
		}

		cand, ok := e.buildLegChainForTrip(edges, s.TripIndex, activeServices, ad)
		if !ok {
			continue
		}
		rawCands = append(rawCands, cand)
		if s.Dep > earliestSec && len(rawCands) >= 12 {
			break
		}
	}

	if len(rawCands) == 0 {
		return tripChainCandidate{}, false
	}

	sort.Slice(rawCands, func(i, j int) bool {
		if rawCands[i].depSec != rawCands[j].depSec {
			return rawCands[i].depSec < rawCands[j].depSec
		}
		return rawCands[i].arrSec < rawCands[j].arrSec
	})

	var futureCands []tripChainCandidate
	var recentCands []tripChainCandidate
	smChecks := 0

	for _, cand := range rawCands {
		if isTrain && smChecks < 6 {
			smChecks++
			if !e.enrichTrainChainWithStopMonitoring(&cand, leg, baseDate, true) {
				continue
			}
			if int(cand.depSec) < minValidDep {
				continue
			}
			if isActiveLeg && !req.HasBoarded && !req.ForceSnapToNow && !fastApproach &&
				cand.tripIndex == leg.TripIndex && nowSec > cand.depSec+45 {
				continue
			}
		}
		if cand.depSec >= earliestSec {
			futureCands = append(futureCands, cand)
		} else {
			recentCands = append(recentCands, cand)
		}
		if len(futureCands) >= 2 && (len(recentCands) >= 1 || lookbackSec == 0) && smChecks >= 2 {
			break
		}
	}

	sort.Slice(futureCands, func(i, j int) bool {
		if futureCands[i].depSec != futureCands[j].depSec {
			return futureCands[i].depSec < futureCands[j].depSec
		}
		return futureCands[i].arrSec < futureCands[j].arrSec
	})
	sort.Slice(recentCands, func(i, j int) bool {
		return recentCands[i].depSec > recentCands[j].depSec
	})

	if len(futureCands) == 0 && len(recentCands) == 0 {
		return tripChainCandidate{}, false
	}
	if len(futureCands) == 0 {
		return recentCands[0], true
	}
	if len(recentCands) > 0 {
		bestRecent := recentCands[0]
		bestFuture := futureCands[0]
		gapPast := earliestSec - bestRecent.depSec
		gapFuture := bestFuture.depSec - earliestSec
		if (req.ForceSnapToNow || fastApproach) && gapPast <= 180 &&
			(bestRecent.tripIndex != leg.TripIndex || gapPast <= 45) &&
			(gapPast <= 60 || gapFuture > gapPast*2) {
			return bestRecent, true
		}
		if req.IsAtStop && gapPast <= 60 && bestRecent.tripIndex != leg.TripIndex && gapFuture >= 180 {
			return bestRecent, true
		}
	}

	return futureCands[0], true
}

func applyChainToTransitLeg(
	e *Engine,
	leg *types.TripLeg,
	cand tripChainCandidate,
	baseDate time.Time,
	isTrain bool,
) {
	if leg == nil || len(cand.chain) == 0 {
		return
	}
	first := cand.chain[0]
	last := cand.chain[len(cand.chain)-1]

	leg.TripIndex = cand.tripIndex
	if e != nil && cand.tripIndex > 0 && int(cand.tripIndex-1) < len(e.Net.Trips) {
		if hs := strings.TrimSpace(e.Net.Trips[cand.tripIndex-1].Headsign); hs != "" {
			leg.Headsign = hs
		}
	}

	leg.DepartureTime = baseDate.Add(time.Duration(first.RealDep) * time.Second)
	sDep := baseDate.Add(time.Duration(first.Sched.Dep) * time.Second)
	leg.ScheduledDepartureTime = &sDep
	leg.DepartureDelaySec = first.DepDelaySec

	leg.ArrivalTime = baseDate.Add(time.Duration(last.RealArr) * time.Second)
	sArr := baseDate.Add(time.Duration(last.Sched.Arr) * time.Second)
	leg.ScheduledArrivalTime = &sArr
	leg.ArrivalDelaySec = last.ArrDelaySec

	dur := int(leg.ArrivalTime.Sub(leg.DepartureTime).Seconds())
	if dur < 0 {
		dur = 0
	}
	leg.DurationSec = dur
	leg.IsDelayed = leg.DepartureDelaySec >= 60 || leg.ArrivalDelaySec >= 60

	if isTrain {
		leg.DeparturePlatform = cleanPlatformName(cand.depPlatform)
		leg.ArrivalPlatform = cleanPlatformName(cand.arrPlatform)
		if cand.isLongTrain != nil {
			v := *cand.isLongTrain
			leg.IsLongTrain = &v
		}
	} else {
		leg.DeparturePlatform = ""
		leg.ArrivalPlatform = ""
		leg.IsLongTrain = nil
	}

	for i := range leg.IntermediateStops {
		if i+1 >= len(cand.chain) {
			break
		}
		prevEdgeSched := cand.chain[i]
		nextEdgeSched := cand.chain[i+1]

		arrSec := prevEdgeSched.RealArr
		depSec := nextEdgeSched.RealDep
		if depSec < arrSec {
			depSec = arrSec
		}
		sStopArr := baseDate.Add(time.Duration(prevEdgeSched.Sched.Arr) * time.Second)
		sStopDep := baseDate.Add(time.Duration(nextEdgeSched.Sched.Dep) * time.Second)
		delaySec := nextEdgeSched.DepDelaySec
		if prevEdgeSched.ArrDelaySec > delaySec {
			delaySec = prevEdgeSched.ArrDelaySec
		}

		leg.IntermediateStops[i].ArrivalTime = baseDate.Add(time.Duration(arrSec) * time.Second)
		leg.IntermediateStops[i].DepartureTime = baseDate.Add(time.Duration(depSec) * time.Second)
		leg.IntermediateStops[i].ScheduledArrivalTime = &sStopArr
		leg.IntermediateStops[i].ScheduledDepartureTime = &sStopDep
		leg.IntermediateStops[i].DelaySec = delaySec
		leg.IntermediateStops[i].IsDelayed = delaySec >= 60
	}
}

func estimateRemainingWalkSec(leg types.TripLeg, req RecalculateTripRequest, fallbackSec uint32) (uint32, float64) {
	if req.CurrentLat == nil || req.CurrentLon == nil || (leg.ToLat == 0 && leg.ToLon == 0) {
		return fallbackSec, leg.DistanceKm
	}
	distKm := utils.CoordsGetDistance(*req.CurrentLon, *req.CurrentLat, leg.ToLon, leg.ToLat)
	if distKm <= 0.02 {
		return 0, distKm
	}
	if req.SpeedMps != nil && *req.SpeedMps >= 3.5 {
		sec := uint32((distKm * 1000.0) / *req.SpeedMps)
		return sec, distKm
	}
	speed := walkSpeedKmh
	if leg.Type == types.LegTypeBike {
		speed = bikeSpeedKmh
	}
	sec := uint32((distKm / speed) * 3600.0)
	return sec, distKm
}

func (e *Engine) RecalculateTrip(req RecalculateTripRequest) RecalculateTripResponse {
	if len(req.Trip.Legs) == 0 {
		return RecalculateTripResponse{Updated: false, Reason: "empty_trip"}
	}

	nowParis := utils.NowInParis()
	if req.CurrentTime != nil && !req.CurrentTime.IsZero() {
		nowParis = req.CurrentTime.In(parisLoc)
	}

	baseDate, nowSec := resolveRecalcBaseDate(req.Trip, nowParis)
	activeServices := e.GetActiveServices(nowParis)
	ad := e.GetActiveDelays(nowParis)

	activeIdx := req.ActiveLegIndex
	if activeIdx < 0 {
		activeIdx = 0
	}
	if activeIdx >= len(req.Trip.Legs) {
		return RecalculateTripResponse{Updated: false, Trip: &req.Trip, Reason: "trip_finished"}
	}

	oldArr := req.Trip.ArrivalTime
	updatedTrip := cloneParsedTrip(req.Trip)
	cursorSec := nowSec

	anyChanged := false
	for i := activeIdx; i < len(updatedTrip.Legs); i++ {
		leg := &updatedTrip.Legs[i]

		switch leg.Type {
		case types.LegTypeWalk, types.LegTypeBike:
			if i == activeIdx {
				fallback := uint32(max(0, leg.DurationSec))
				if rem := int(leg.ArrivalTime.In(parisLoc).Sub(nowParis).Seconds()); rem >= 0 && rem < int(fallback) {
					fallback = uint32(rem)
				}
				remSec, distKm := estimateRemainingWalkSec(*leg, req, fallback)
				leg.DepartureTime = baseDate.Add(time.Duration(nowSec) * time.Second)
				leg.ArrivalTime = baseDate.Add(time.Duration(nowSec+remSec) * time.Second)
				leg.DurationSec = int(remSec)
				leg.DistanceKm = distKm
				cursorSec = nowSec + remSec
			} else {
				dur := uint32(max(0, leg.DurationSec))
				if dur == 0 && (leg.FromLat != 0 || leg.FromLon != 0) && (leg.ToLat != 0 || leg.ToLon != 0) {
					dKm := utils.CoordsGetDistance(leg.FromLon, leg.FromLat, leg.ToLon, leg.ToLat)
					speed := walkSpeedKmh
					if leg.Type == types.LegTypeBike {
						speed = bikeSpeedKmh
					}
					dur = uint32((dKm / speed) * 3600.0)
				}
				leg.DepartureTime = baseDate.Add(time.Duration(cursorSec) * time.Second)
				leg.ArrivalTime = baseDate.Add(time.Duration(cursorSec+dur) * time.Second)
				leg.DurationSec = int(dur)
				cursorSec += dur
			}
			anyChanged = true

		case types.LegTypeTransfer:
			var nextTransitFrom string
			if i+1 < len(updatedTrip.Legs) {
				nextTransitFrom = updatedTrip.Legs[i+1].FromSID
			}
			var prevTransitTo string
			if i > 0 {
				prevTransitTo = updatedTrip.Legs[i-1].ToSID
			}
			minBuf := uint32(e.lookupMinTransferSec(prevTransitTo, nextTransitFrom))
			if i == activeIdx {
				startSec := timeToSecFromBase(leg.DepartureTime, baseDate)
				if i > 0 {
					startSec = timeToSecFromBase(updatedTrip.Legs[i-1].ArrivalTime, baseDate)
				}
				leg.DepartureTime = baseDate.Add(time.Duration(startSec) * time.Second)
				if req.IsAtStop {
					cursorSec = nowSec
				} else if nowSec > cursorSec {
					cursorSec = nowSec
				}
			} else {
				leg.DepartureTime = baseDate.Add(time.Duration(cursorSec) * time.Second)
				cursorSec += minBuf
			}

		case types.LegTypeTransit:
			edges, okEdges := e.collectTransitLegEdges(*leg)
			if !okEdges {
				arrSec := timeToSecFromBase(leg.ArrivalTime, baseDate)
				if arrSec > cursorSec {
					cursorSec = arrSec
				} else {
					cursorSec += uint32(max(0, leg.DurationSec))
				}
				continue
			}

			isTrain := leg.Route != nil && e.IsTrainRoute(leg.Route.RID)
			isActive := i == activeIdx
			alreadyOnboard := isActive && (req.HasBoarded || (req.ActiveStopPos != nil && *req.ActiveStopPos >= 1))

			var cand tripChainCandidate
			var okCand bool
			if alreadyOnboard {
				cand, okCand = e.findOnboardTripCandidate(*leg, edges, req, nowSec, baseDate, activeServices, ad, isTrain)
			} else {
				earliest := cursorSec
				if isActive && nowSec > earliest && !req.ForceSnapToNow {
					earliest = nowSec
				}
				if isActive && req.IsAtStop && req.ForceSnapToNow {
					earliest = nowSec
				}
				cand, okCand = e.findBoardingTripCandidate(*leg, edges, isActive, earliest, nowSec, req, baseDate, activeServices, ad, isTrain)
			}

			if !okCand {
				lineName := "cette ligne"
				if leg.Route != nil && leg.Route.ShortName != "" {
					lineName = "la ligne " + leg.Route.ShortName
				}
				finalizeRecalculatedTripSummary(&updatedTrip)
				return RecalculateTripResponse{
					Updated:           anyChanged,
					Trip:              &updatedTrip,
					NoService:         true,
					NoServiceLegIndex: i,
					NoServiceMessage:  fmt.Sprintf("no departure possible %s", lineName),
					ShiftSec:          int(updatedTrip.ArrivalTime.Sub(oldArr).Seconds()),
					Reason:            "no_service",
				}
			}

			applyChainToTransitLeg(e, leg, cand, baseDate, isTrain)
			anyChanged = true

			if i > 0 && updatedTrip.Legs[i-1].Type == types.LegTypeTransfer {
				tr := &updatedTrip.Legs[i-1]
				tr.ArrivalTime = leg.DepartureTime
				dur := int(tr.ArrivalTime.Sub(tr.DepartureTime).Seconds())
				if dur < 0 {
					dur = 0
				}
				tr.DurationSec = dur
			}

			cursorSec = timeToSecFromBase(leg.ArrivalTime, baseDate)
		}
	}

	finalizeRecalculatedTripSummary(&updatedTrip)
	shiftSec := int(updatedTrip.ArrivalTime.Sub(oldArr).Seconds())

	return RecalculateTripResponse{
		Updated:  anyChanged,
		Trip:     &updatedTrip,
		ShiftSec: shiftSec,
		Reason:   "recalculated",
	}
}

func finalizeRecalculatedTripSummary(trip *types.ParsedTrip) {
	if trip == nil || len(trip.Legs) == 0 {
		return
	}
	trip.DepartureTime = trip.Legs[0].DepartureTime
	trip.ArrivalTime = trip.Legs[len(trip.Legs)-1].ArrivalTime
	dur := int(trip.ArrivalTime.Sub(trip.DepartureTime).Seconds())
	if dur < 0 {
		dur = 0
	}
	trip.DurationSec = dur

	walkDur := 0
	bikeDur := 0
	for _, l := range trip.Legs {
		switch l.Type {
		case types.LegTypeWalk, types.LegTypeTransfer:
			walkDur += max(0, l.DurationSec)
		case types.LegTypeBike:
			bikeDur += max(0, l.DurationSec)
		}
	}
	trip.WalkingDuration = walkDur
	trip.BikeDuration = bikeDur
}
