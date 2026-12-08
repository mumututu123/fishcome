package sim

import (
	"errors"
	"math"
	"slices"
)

func (w *AmbientWorld) SceneryCount() int {
	n := 1 // the monument is not represented as a scene
	for id := range w.Scenes {
		if op := w.Ops[id]; op != nil && op.Kind == "scene" {
			n++
		}
	}
	return n
}

func (w *AmbientWorld) sceneCells(id string) []*CharCell {
	var cells []*CharCell
	for _, c := range w.Cells {
		if c.Kind == "scene" && c.Entity == id {
			cells = append(cells, c)
		}
	}
	return cells
}

// Scene operations ignore loose food, but not seaweed, fish or natural
// scenery (including predators). The scene's own previous pose is ignored.
func (w *AmbientWorld) sceneryFits(ignore string) func(x, y float64) bool {
	fish, scenery := w.fishPositions(), w.scenery(true)
	for _, c := range w.Cells {
		if c.Kind == "seaweed" {
			fish[fracKey(c.X, c.Y)] = true
		}
	}
	return func(x, y float64) bool {
		k := fracKey(x, y)
		s := scenery[k].scene
		return WaterAt(&w.Depths, x, y) && !fish[k] && (s == nil || s.ID == ignore)
	}
}

func (w *AmbientWorld) applyScenery(op *Operation) error {
	if op.Kind == "scene" {
		fits := w.sceneryFits("")
		for _, c := range op.Cells {
			if !fits(float64(op.X)+float64(c.X), float64(op.Y)+float64(c.Y)) {
				return errors.New("造景不能覆盖鱼、海草或已有造景")
			}
		}
		w.Scenes[op.ID] = &SceneState{ID: op.ID, Actor: op.Actor, Nick: op.Nick, X: float64(op.X), Y: float64(op.Y), PosAt: op.T, PoseID: op.ID}
		w.drawingCells(op)
		return nil
	}
	s := w.Scenes[op.Scene]
	if s == nil {
		return errors.New("造景已不存在")
	}
	if s.ID == ChatFloor {
		return errors.New("海底聊天记忆已固化，不能编辑、搬动或删除")
	}
	cells := w.sceneCells(s.ID)
	switch op.Kind {
	case "sceneDelete":
		for _, c := range cells {
			deleteSceneCell(c, op)
		}
		delete(w.Scenes, s.ID)
	case "sceneMove":
		fits := w.sceneryFits(s.ID)
		for _, c := range cells {
			if !fits(float64(op.X)+c.X, float64(op.Y)+c.Y) {
				return errors.New("这里会覆盖鱼、海草或其他造景")
			}
		}
		s.X, s.Y, s.PosAt, s.PoseID = float64(op.X), float64(op.Y), op.T, op.ID
	case "sceneEdit":
		for _, c := range cells {
			if c.ID == op.Cell && ValidGlyph(op.Ch) && glyphColor.MatchString(op.Color) {
				c.Ch, c.Color, c.EditAt = op.Ch, op.Color, op.T
				return nil
			}
		}
		return errors.New("鱼元无效")
	default:
		return w.transformScene(s, cells, op)
	}
	return nil
}

func deleteSceneCell(c *CharCell, op *Operation) {
	transitionFeedingCell(c, "burn", "", PathEvent{ID: op.ID, T: op.T, Reason: "delete"}, true, c.X, c.Y)
}

type sceneTransformCell struct {
	c     *CharCell
	x, y  float64
	fresh bool
}

func (w *AmbientWorld) transformScene(s *SceneState, cells []*CharCell, op *Operation) error {
	b := feedingBounds(cells)
	var next []sceneTransformCell
	switch {
	case op.Kind == "sceneRotate":
		for _, c := range cells {
			next = append(next, sceneTransformCell{c, b.minX + b.maxY - c.Y, b.minY + c.X - b.minX, false})
		}
	case op.Factor == 2:
		for _, c := range cells {
			for x := 0; x < 2; x++ {
				for y := 0; y < 2; y++ {
					next = append(next, sceneTransformCell{c, b.minX + (c.X-b.minX)*2 + float64(x), b.minY + (c.Y-b.minY)*2 + float64(y), x != 0 || y != 0})
				}
			}
		}
	case op.Factor == .5:
		slices.SortFunc(cells, func(a, b *CharCell) int { return w.compareID(a.ID, b.ID) })
		seen := map[FracKey]bool{}
		for _, c := range cells {
			x, y := b.minX+math.Floor((c.X-b.minX)/2), b.minY+math.Floor((c.Y-b.minY)/2)
			k := fracKey(x, y)
			if !seen[k] {
				seen[k] = true
				next = append(next, sceneTransformCell{c, x, y, false})
			}
		}
	default:
		return errors.New("缩放无效")
	}
	expected := 0
	for _, n := range next {
		if n.fresh {
			expected++
		}
	}
	if op.Cost != expected {
		return errors.New("缩放费用不一致")
	}
	seen := map[FracKey]bool{}
	for _, n := range next {
		k := fracKey(s.X+n.x, s.Y+n.y)
		if seen[k] {
			return errors.New("造景跨越整圈后会重叠，不能继续放大")
		}
		seen[k] = true
	}
	fits := w.sceneryFits(s.ID)
	for _, n := range next {
		if !fits(s.X+n.x, s.Y+n.y) {
			return errors.New("变形会覆盖鱼、海草或其他造景")
		}
	}
	retained := map[string]bool{}
	for _, n := range next {
		if !n.fresh {
			retained[n.c.ID] = true
		}
	}
	for _, c := range cells {
		if !retained[c.ID] {
			deleteSceneCell(c, op)
		}
	}
	for i, n := range next {
		if n.fresh {
			c := *n.c
			c.Wild, c.Plankton, c.Ghost = nil, nil, nil
			c.ID, c.Payer, c.X, c.Y, c.Path, c.Created, c.EditAt = op.ID+":"+itoa(i), op.Actor, n.x, n.y, []PathEvent{}, op.T, op.T
			w.Cells = append(w.Cells, &c)
		} else {
			n.c.X, n.c.Y, n.c.EditAt = n.x, n.y, op.T
		}
	}
	s.PosAt, s.PoseID = op.T, op.ID
	return nil
}
