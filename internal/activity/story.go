package activity

import (
	"errors"
	"strings"
)

// A read-only engine: the archive is the save, so an ambiguous outcome
// never triggers blind replay of a command on a separate external process.
type storyEngine interface {
	scene(save string) (scene, error)
}

type scene struct {
	ID       string
	Dialogue string
	Options  []option
}
type option struct{ Label, Next string }

var errUnknown = errors.New("unknown story outcome")

type station struct{}

func (station) scene(save string) (scene, error) {
	switch save {
	case "station/v1/1":
		return scene{save, "雨停以后，候车室的钟慢了七分钟。小澄说：「别急着拨快它。我上次离开这里时，钟也停过。」", []option{{"翻开值班簿", "station/v1/2"}}}, nil
	case "station/v1/2":
		return scene{save, "小澄指着两条字迹相同的记录。「这是巧合吗？最后一班车快到了，你想怎么做？」", []option{{"先去站台等车", "station/v1/train"}, {"核对值班簿上的时间", "station/v1/log"}}}, nil
	case "station/v1/train":
		return scene{ID: save, Dialogue: "车门打开，司机递来一只旧怀表。它和候车室的钟分秒不差。小澄笑了：「看来今天我们都不算晚。」"}, nil
	case "station/v1/log":
		return scene{ID: save, Dialogue: "两页纸之间夹着一张维修单，注明每日校时。小澄把它折成书签。「下次一起来看看，他们怎么修好这七分钟。」"}, nil
	default:
		return scene{}, errUnknown
	}
}

// Preference is based only on visible labels and the current dialogue.
// The next save ID is resolved after choosing, never scored.
func choose(dialogue string, labels []string) int {
	if strings.ContainsAny(dialogue, "?？") {
		for i, label := range labels {
			if strings.Contains(label, "核对") {
				return i
			}
		}
	}
	return 0
}

func play(engine storyEngine, w *work, e *entry) error {
	current, err := engine.scene(w.Save)
	if err != nil {
		return err
	}
	if current.ID != w.Save || current.Dialogue == "" || len(current.Dialogue) > maxChapter ||
		(len(current.Options) == 0) != (len(w.Entries)+1 == w.Total) {
		return errUnknown
	}
	for _, seen := range w.Entries {
		if seen.Location == current.ID {
			return errUnknown
		}
	}
	e.Location = current.ID
	e.Quote = current.Dialogue
	e.Bytes = len(current.Dialogue)
	e.Digest = digest([]byte(current.Dialogue))
	for _, opt := range current.Options {
		if opt.Label == "" || opt.Next == "" || opt.Next == current.ID {
			return errUnknown
		}
		e.Options = append(e.Options, opt.Label)
	}
	if len(e.Options) > 0 {
		choice := choose(e.Quote, e.Options)
		e.Choice = e.Options[choice]
		e.Opinion = "我想" + e.Choice + "。"
		if len(e.Options) > 1 && strings.Contains(e.Choice, "核对") {
			e.Opinion += "遇到疑问，我更想先找记录来印证。"
		}
		w.Save = current.Options[choice].Next
		e.Next = w.Save
		e.Question = "你会作出一样的选择吗？"
	} else {
		e.Opinion = "我想再回头看看，结尾和开场的钟是怎么呼应的。"
		e.Question = "这个结局改变了你对开场的理解吗？"
	}
	return nil
}
