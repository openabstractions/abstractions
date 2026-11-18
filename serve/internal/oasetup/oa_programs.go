package oasetup

import "runtime"

// OA's own program images by file stem. Each site that names OA's programs
// reads one of these two sets.
//
// oaRuntimeProgramStems are the runtime's images: the console image, which is
// also the supervisor and the CLI. Model hosting admits these alone, since
// only the runtime serves models.
//
// oaProgramStems adds the person's operator programs installed beside them:
// the Panel, and the Asks presenter that draws native questions and
// notifications for it. Operator credentials, factory reset's running-process
// check and the upgrade stop set read this set.
var OaRuntimeProgramStems = []string{"openabstractions"}

// OaWindowlessStem is the windowless stub. It
// starts openabstractions with no console window and makes no OA call, so no
// authority set names it. The upgrade stop closes it as an installed program,
// and isolated nominations keep its name reserved.
const OaWindowlessStem = "openabstractionsw"

var OaProgramStems = append(OaRuntimeProgramStems[:len(OaRuntimeProgramStems):len(OaRuntimeProgramStems)], OaPanelProgramStem, OaPresenterProgramStem)

const OaPanelProgramStem = "Abstraction Panel"

// OaPresenterProgramStem is the Asks presenter's image.
const OaPresenterProgramStem = "OpenAbstractions Presenter"

// OaProgramFiles is stems as this platform's program file names.
func OaProgramFiles(stems []string) []string {
	files := make([]string, len(stems))
	for i, stem := range stems {
		files[i] = stem
		if runtime.GOOS == "windows" {
			files[i] += ".exe"
		}
	}
	return files
}
