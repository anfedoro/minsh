package shell

import (
	_ "embed"
	"encoding/json"
	"errors"
)

//go:generate cp ../../../src/minsh_server/shell_help.json shell_help.json
//go:embed shell_help.json
var helpJSON []byte

var topics = func() map[string]string {
	var data map[string]string
	if err := json.Unmarshal(helpJSON, &data); err != nil {
		panic(err)
	}
	return data
}()

var guide = topics["guide"]
var badHelp = errors.New("unknown help topic or extra arguments. Run help for the command list")

func helpTopic(stages [][]string) (string, error) {
	a := stages[0]
	topic := "help"
	switch {
	case a[0] == "help":
		if len(a) > 2 {
			return "", badHelp
		}
		if len(a) == 2 && a[1] != "--help" {
			topic = a[1]
		}
	case len(a) == 2 && a[1] == "--help" && topics[a[0]] != "":
		topic = a[0]
	default:
		return "", nil
	}
	if len(stages) != 1 || topics[topic] == "" || topic == "guide" {
		return "", badHelp
	}
	return topic, nil
}
