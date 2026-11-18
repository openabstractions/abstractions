package main

import (
	"os"
	"testing"
)

func init() {
	addListLane("python", func(t *testing.T, d *Definition) {
		python := os.Getenv("PYTHON")
		if python == "" {
			t.Skip("PYTHON missing")
		}
		dir := t.TempDir()
		scenarios := listFixture(t, dir)
		writeNamespaceFile(t, dir, "rec.py", genPy(d))
		writeNamespaceFile(t, dir, "runner.py", listPythonRunner)
		judgeListRun(t, scenarios, runListProbe(t, dir, python, "runner.py"))
	})
}

// The runners share one form: a stand-in that serves the script and checks
// each cursor and limit, the items helper read step by step, then the all
// helper against a fresh stand-in.
const listPythonRunner = `import json
import rec

script = json.load(open("script.json", encoding="utf-8"))


class StandIn:
    def __init__(self, calls, limit, field):
        self.calls, self.limit, self.field, self.n, self.bad = calls, limit, field, 0, ""

    def exchange_frame(self, raw):
        q = json.loads(raw)["arguments"]
        if self.n >= len(self.calls):
            self.bad = "a call past the script"
            raise OSError(self.bad)
        c = self.calls[self.n]
        self.n += 1
        if q.get(self.field) != c["cursor"] or q["limit"] != self.limit:
            self.bad = "call %d sent %r" % (self.n, q)
        return c["reply"].encode()


def describe(e):
    if isinstance(e, rec.ListRefusal):
        return "refused:" + e.outcome
    if isinstance(e, rec.ServiceError):
        return "error:" + e.code
    return "untyped:" + repr(e)


report = {}
def ids(records):
    return ",".join(r.id for r in records)


for sc in script["scenarios"]:
    if sc["method"] == "ObserveEntries":
        follow = StandIn(sc["calls"], script["limit"], sc["field"])
        steps, given, end = [], 0, "end"
        it = rec.BookClient(follow).observe_entries_pages(sc["start"], script["limit"], 0)
        while True:
            try:
                page = next(it)
            except StopIteration:
                break
            except rec.ListRestart:
                steps.append("restart")
                continue
            except Exception as e:
                end = describe(e)
                break
            steps.append(getattr(page.outcome, "value", page.outcome) + ":" + ids(page.entries))
            given += 1
            if given == sc.get("stop_after", 0):
                end = "stopped"
                it.close()
                break
        report[sc["name"]] = {"steps": steps + [end], "steps_calls": follow.n, "bad": follow.bad}
        continue
    if sc["method"] == "ListShelves":
        pages = StandIn(sc["calls"], script["limit"], sc["field"])
        steps, end = [], "end"
        it = rec.BookClient(pages).list_shelves_pages(script["limit"])
        while True:
            try:
                page = next(it)
            except StopIteration:
                break
            except rec.ListRestart:
                steps.append("restart")
                continue
            except Exception as e:
                end = describe(e)
                break
            steps.append("page:" + ids(page.books) + "|" + ids(page.notes))
        report[sc["name"]] = {"pages": steps + [end], "pages_calls": pages.n, "bad": pages.bad}
        continue
    items = StandIn(sc["calls"], script["limit"], sc["field"])
    steps, given, end = [], 0, "end"
    it = rec.BookClient(items).list_entries_items(script["limit"])
    while True:
        try:
            item = next(it)
        except StopIteration:
            break
        except rec.ListRestart:
            steps.append("restart")
            continue
        except Exception as e:
            end = describe(e)
            break
        steps.append("item:" + item.id)
        given += 1
        if given == sc.get("stop_after", 0):
            end = "stopped"
            it.close()
            break
    steps.append(end)
    all_ = StandIn(sc["calls"], script["limit"], sc["field"])
    try:
        summary = "all:" + ",".join(e.id for e in rec.BookClient(all_).list_entries_all(script["limit"]))
    except Exception as e:
        summary = describe(e)
    report[sc["name"]] = {"items": steps, "items_calls": items.n, "all": summary, "all_calls": all_.n, "bad": items.bad + all_.bad}
print(json.dumps(report))
`
