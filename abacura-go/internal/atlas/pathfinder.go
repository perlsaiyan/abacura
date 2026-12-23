package atlas

import (
	"container/heap"
	"fmt"
	"strings"
)

// SpecialExit allows conditional teleport/recall/home exits during pathfinding.
type SpecialExit struct {
	Check func(room Room) bool
	Exit  Exit
}

// PathOptions configures Dijkstra/A* routing constraints.
type PathOptions struct {
	CharLevel      int
	AvoidVnums     map[string]struct{}
	AvoidTerrains  map[string]struct{}
	AllowedVnums   map[string]struct{}
	SpecialExits   []SpecialExit
	MaxNodes       int
	AllowLocked    bool
	AllowDeathtrap bool
}

// TravelStep is a single hop along a computed path.
type TravelStep struct {
	FromVnum string
	Exit     Exit
	Cost     float64
}

// TravelPath represents an ordered route to a destination room.
type TravelPath struct {
	Destination Room
	Steps       []TravelStep
	TotalCost   float64
	NodesVisited int
}

// Commands flattens all steps into executable MUD commands.
func (p *TravelPath) Commands() []string {
	var cmds []string
	for _, s := range p.Steps {
		cmds = append(cmds, s.Exit.EffectiveCommands()...)
	}
	return cmds
}

// Simplified returns a compact speedwalk-like summary (e.g., "3n;2e;open gate n;n").
func (p *TravelPath) Simplified() string {
	cmds := p.Commands()
	if len(cmds) == 0 {
		return ""
	}
	var out []string
	i := 0
	for i < len(cmds) {
		j := i + 1
		for j < len(cmds) && cmds[j] == cmds[i] {
			j++
		}
		cnt := j - i
		if cnt > 1 {
			out = append(out, fmt.Sprintf("%d%s", cnt, cmds[i]))
		} else {
			out = append(out, cmds[i])
		}
		i = j
	}
	return strings.Join(out, ";")
}

// TruncateFrom trims the path to begin at currentVnum if it lies along the remaining route.
func (p *TravelPath) TruncateFrom(currentVnum string) bool {
	for i, s := range p.Steps {
		if s.FromVnum == currentVnum {
			p.Steps = p.Steps[i:]
			return true
		}
	}
	return false
}

type pqItem struct {
	vnum     string
	priority float64 // g + h
	gCost    float64
}

type pqHeap []pqItem

func (h pqHeap) Len() int           { return len(h) }
func (h pqHeap) Less(i, j int) bool { return h[i].priority < h[j].priority }
func (h pqHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *pqHeap) Push(x any)        { *h = append(*h, x.(pqItem)) }
func (h *pqHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

type cameFromEntry struct {
	prevVnum string
	exit     Exit
	stepCost float64
}

// FindPath computes the lowest-cost path from startVnum to goalVnum using A* (if heuristic set) or Dijkstra.
func (w *World) FindPath(startVnum, goalVnum string, opts PathOptions) (*TravelPath, bool) {
	paths := w.FindNearest(startVnum, map[string]struct{}{goalVnum: {}}, 1, opts)
	if len(paths) == 0 {
		return nil, false
	}
	return paths[0], true
}

// FindNearest returns up to maxResults lowest-cost paths from startVnum to any vnum in goalVnums.
func (w *World) FindNearest(startVnum string, goalVnums map[string]struct{}, maxResults int, opts PathOptions) []*TravelPath {
	if maxResults <= 0 {
		maxResults = 1
	}
	maxNodes := opts.MaxNodes
	if maxNodes <= 0 {
		maxNodes = 60000
	}

	w.mu.RLock()
	defer w.mu.RUnlock()

	if _, ok := w.rooms[startVnum]; !ok {
		if w.dynamicExits == nil || len(w.dynamicExits(startVnum)) == 0 {
			return nil
		}
	}

	var singleGoal string
	if len(goalVnums) == 1 {
		for g := range goalVnums {
			singleGoal = g
		}
	}

	frontier := &pqHeap{{vnum: startVnum, priority: 0, gCost: 0}}
	heap.Init(frontier)

	bestCost := map[string]float64{startVnum: 0}
	cameFrom := make(map[string]cameFromEntry)
	foundGoals := make(map[string]struct{})

	var results []*TravelPath
	visited := 0

	isImm := opts.CharLevel >= 200
	allowLocked := opts.AllowLocked || isImm
	allowDT := opts.AllowDeathtrap || isImm

	for frontier.Len() > 0 && visited < maxNodes {
		cur := heap.Pop(frontier).(pqItem)
		if cur.gCost > bestCost[cur.vnum] {
			continue // stale heap entry
		}
		visited++

		if _, isGoal := goalVnums[cur.vnum]; isGoal {
			if _, already := foundGoals[cur.vnum]; !already {
				foundGoals[cur.vnum] = struct{}{}
				results = append(results, reconstructPath(w.rooms[cur.vnum], startVnum, cur.vnum, cameFrom, cur.gCost, visited))
				if len(results) >= maxResults {
					return results
				}
			}
		}

		curRoom := w.rooms[cur.vnum]
		if curRoom == nil && (w.dynamicExits == nil || len(w.dynamicExits(cur.vnum)) == 0) {
			continue
		}
		if cur.vnum != startVnum {
			if _, avoid := opts.AvoidVnums[cur.vnum]; avoid {
				continue
			}
			if len(opts.AllowedVnums) > 0 {
				if _, ok := opts.AllowedVnums[cur.vnum]; !ok {
					continue
				}
			}
			if curRoom != nil {
				if !allowDT && curRoom.Deathtrap {
					continue
				}
				if ts, ok := w.terrains[curRoom.Terrain]; ok && ts.Impassable {
					continue
				}
				if len(opts.AvoidTerrains) > 0 {
					if _, blocked := opts.AvoidTerrains[curRoom.Terrain]; blocked {
						continue
					}
				}
			}
		}

		visitExit := func(ex Exit, allowVirtual bool) {
			if ex.ToVnum == "" {
				return
			}
			if !allowLocked && ex.Locks {
				return
			}
			if !allowDT && ex.Deathtrap {
				return
			}
			if opts.CharLevel > 0 && !isImm {
				if ex.MinLevel > 0 && opts.CharLevel < ex.MinLevel {
					return
				}
				if ex.MaxLevel > 0 && opts.CharLevel > ex.MaxLevel {
					return
				}
			}
			toRoom := w.rooms[ex.ToVnum]
			if toRoom == nil && !allowVirtual {
				return
			}
			if toRoom != nil {
				if !allowDT && toRoom.Deathtrap {
					return
				}
				if ts, ok := w.terrains[toRoom.Terrain]; ok && ts.Impassable {
					return
				}
				if len(opts.AvoidTerrains) > 0 {
					if _, blocked := opts.AvoidTerrains[toRoom.Terrain]; blocked {
						return
					}
				}
			}

			stepCost := ex.Weight
			if stepCost <= 0 {
				if toRoom != nil {
					stepCost = w.terrainWeightLocked(toRoom.Terrain)
				} else {
					// Slight penalty over mapped Field (3.0) so pathfinder prefers known Field tiles
					// while still seamlessly routing across unvisited Wilderness tiles!
					stepCost = 4.0
				}
			}
			newCost := cur.gCost + stepCost
			if prev, seen := bestCost[ex.ToVnum]; !seen || newCost < prev {
				bestCost[ex.ToVnum] = newCost
				cameFrom[ex.ToVnum] = cameFromEntry{
					prevVnum: cur.vnum,
					exit:     ex,
					stepCost: stepCost,
				}
				h := 0.0
				if w.heuristic != nil && singleGoal != "" {
					h = w.heuristic(ex.ToVnum, singleGoal)
				}
				heap.Push(frontier, pqItem{
					vnum:     ex.ToVnum,
					priority: newCost + h,
					gCost:    newCost,
				})
			}
		}

		if curRoom != nil {
			for _, ex := range curRoom.Exits {
				visitExit(ex, false)
			}
		}
		if w.dynamicExits != nil {
			for dir, ex := range w.dynamicExits(cur.vnum) {
				if curRoom == nil {
					visitExit(ex, true)
				} else if existing, exists := curRoom.Exits[dir]; !exists || existing.ToVnum == "" {
					visitExit(ex, true)
				}
			}
		}
		if curRoom != nil {
			for _, se := range opts.SpecialExits {
				if se.Check == nil || se.Check(*curRoom) {
					visitExit(se.Exit, false)
				}
			}
		}
	}

	return results
}

func (w *World) terrainWeightLocked(name string) float64 {
	if ts, ok := w.terrains[name]; ok {
		if ts.Impassable {
			return 1e6
		}
		if ts.Weight > 0 {
			return ts.Weight
		}
	}
	return 1.0
}

func reconstructPath(dest *Room, startVnum, goalVnum string, cameFrom map[string]cameFromEntry, totalCost float64, visited int) *TravelPath {
	var steps []TravelStep
	cur := goalVnum
	for cur != startVnum {
		cf, ok := cameFrom[cur]
		if !ok {
			break
		}
		steps = append(steps, TravelStep{
			FromVnum: cf.prevVnum,
			Exit:     cf.exit,
			Cost:     cf.stepCost,
		})
		cur = cf.prevVnum
	}
	for i, j := 0, len(steps)-1; i < j; i, j = i+1, j-1 {
		steps[i], steps[j] = steps[j], steps[i]
	}
	var destCopy Room
	if dest != nil {
		destCopy = *dest
	} else {
		destCopy = Room{Vnum: goalVnum}
	}
	return &TravelPath{
		Destination:  destCopy,
		Steps:        steps,
		TotalCost:    totalCost,
		NodesVisited: visited,
	}
}
