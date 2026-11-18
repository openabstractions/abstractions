use abstraction_facade_asks::{wire as asks, AsksMachine};
use abstraction_facade_config::{wire as config, ConfigMachine};
use asks::{QuestionApplication as _, QuestionOperator as _};
use config::{ConfigEditor as _, ConfigObserver as _, ConfigReader as _};
use abstraction_facade_native::Machine;
use std::collections::BTreeMap;

fn settings(v: &config::UserSettings) -> config::UserSettings {
    config::UserSettings {
        nas_store: v.nas_store.clone(),
        store: v.store.clone(),
        log_sink: v.log_sink.clone(),
        log_service: v.log_service.clone(),
        off: v.off.clone(),
    }
}

fn question(request_key: &str, host: &str) -> asks::ApplicationQuestion {
    let mut slots = BTreeMap::new();
    slots.insert("host".to_string(), host.to_string());
    asks::ApplicationQuestion {
        request_key: request_key.into(),
        key: "download.reach".into(),
        slots,
    }
}

fn config_and_questions(machine: &Machine, policy_file: &str) {
    let set_policy = |mode: &str| std::fs::write(policy_file, mode).unwrap();
    let editor = machine.resolve_config_editor(vec![], abstraction_facade_native::Scope::Local).unwrap();
    let before = editor.read_user().unwrap();
    let mut values = settings(&before.values);
    values.off.insert("rust-edit".into(), "applied".into());
    let applied = editor.replace_user(before.revision.clone(), values).unwrap();
    assert_eq!(applied.outcome, "applied");
    assert_eq!(applied.snapshot.values.off["rust-edit"], "applied");
    assert_eq!(editor.read_user().unwrap().revision, applied.snapshot.revision);
    let stale = editor.replace_user(before.revision.clone(), settings(&before.values)).unwrap();
    assert_eq!((stale.outcome.as_str(), stale.snapshot.revision.as_str()), ("conflict", applied.snapshot.revision.as_str()));
    for mode in ["forbidden", "unavailable"] {
        set_policy(mode);
        let refused = editor.replace_user(applied.snapshot.revision.clone(), settings(&before.values)).unwrap();
        assert_eq!(refused.outcome, mode);
        assert!(refused.snapshot.revision.is_empty() && refused.snapshot.values.off.is_empty());
        assert_eq!(editor.read_user().unwrap().revision, applied.snapshot.revision, "{mode} edit changed settings");
    }
    set_policy("permit");
    println!("PASS config editor applied, conflict, forbidden and unavailable with unchanged revision");

    let reader = machine.resolve_config_reader(vec![], abstraction_facade_native::Scope::Local).unwrap();
    let observer = machine.resolve_config_observer(vec![], abstraction_facade_native::Scope::Local).unwrap();
    assert_eq!(reader.read(config::RunOverrides::default()).unwrap().off["rust-edit"], "applied");
    let first = observer.observe(config::RunOverrides::default(), String::new(), 0).unwrap();
    assert!(first.outcome == "snapshot" && !first.cursor.is_empty(), "first observation {}", first.outcome);
    assert_eq!(first.snapshot.as_ref().unwrap().off["rust-edit"], "applied");
    let unchanged = observer.observe(config::RunOverrides::default(), first.cursor.clone(), 0).unwrap();
    assert!(unchanged.outcome == "unchanged" && unchanged.snapshot.is_none() && unchanged.cursor == first.cursor);
    let current = editor.read_user().unwrap();
    let mut observed = settings(&current.values);
    observed.off.insert("rust-observed".into(), "yes".into());
    assert_eq!(editor.replace_user(current.revision.clone(), observed).unwrap().outcome, "applied");
    let changed = observer.observe(config::RunOverrides::default(), first.cursor.clone(), 3000).unwrap();
    assert!(changed.outcome == "snapshot" && changed.cursor != first.cursor, "waiting observation {}", changed.outcome);
    assert_eq!(changed.snapshot.as_ref().unwrap().off["rust-observed"], "yes");
    assert_eq!(reader.read(config::RunOverrides::default()).unwrap().off["rust-observed"], "yes");
    println!("PASS config reader and observer: snapshot, unchanged, waiting snapshot after an edit");

    let questions = machine.resolve_asks_application(vec![], abstraction_facade_native::Scope::Local).unwrap();
    let operator = machine.resolve_asks_operator(vec![], abstraction_facade_native::Scope::Local).unwrap();
    let kept = questions.ask(question("rust-answered", "kept.example")).unwrap();
    assert_eq!(kept.outcome, "pending");
    let kept_id = kept.answer.as_ref().unwrap().id.clone();
    assert_eq!(questions.ask(question("rust-answered", "kept.example")).unwrap().answer.unwrap().id, kept_id);
    assert_eq!(questions.ask(question("rust-answered", "other.example")).unwrap().outcome, "conflict");
    assert_eq!(questions.observe("rust-answered".into(), 0).unwrap().outcome, "pending");
    let retiring = questions.ask(question("rust-retired", "retired.example")).unwrap();
    let retiring_id = retiring.answer.unwrap().id;

    let page = operator.list_questions(String::new(), 16).unwrap();
    assert!(page.outcome == "page" && page.complete && page.records.len() == 2);
    let decision = operator.answer_question(kept_id.clone(), "once".into()).unwrap();
    assert_eq!(decision.outcome, "answered");
    assert_eq!(decision.record.as_ref().unwrap().option, "once");
    let replay = operator.answer_question(kept_id.clone(), "once".into()).unwrap();
    assert_eq!(replay.record.unwrap().answered, decision.record.unwrap().answered);
    assert_eq!(operator.answer_question(kept_id.clone(), "refuse".into()).unwrap().outcome, "conflict");
    let observed = questions.observe("rust-answered".into(), 0).unwrap();
    assert!(observed.outcome == "answered" && observed.answer.unwrap().option == "once");

    let retired = operator.retire_question(retiring_id.clone()).unwrap();
    assert_eq!(retired.outcome, "retired");
    let record = retired.record.unwrap();
    assert!(record.id == retiring_id && record.option.is_empty());
    let retired_replay = operator.retire_question(retiring_id.clone()).unwrap();
    assert!(retired_replay.outcome == "retired" && retired_replay.record.is_none());
    assert_eq!(questions.observe("rust-retired".into(), 0).unwrap().outcome, "gone");
    assert_eq!(questions.ask(question("rust-retired", "retired.example")).unwrap().outcome, "gone");
    assert_eq!(operator.retire_question("rust-never-admitted".into()).unwrap().outcome, "unknown");
    assert_eq!(operator.answer_question(retiring_id.clone(), "once".into()).unwrap().outcome, "unknown");
    let remaining = operator.list_questions(String::new(), 16).unwrap();
    assert!(remaining.records.len() == 1 && remaining.records[0].id == kept_id);
    println!("PASS questions ask/observe and operator list, answer, conflict, retire, replay, gone and unknown");
    println!("RETAINED {kept_id}");
}

fn main() {
    let a: Vec<String> = std::env::args().collect();
    if a.len() == 2 && a[1] == "--help" {
        println!("config-asks-consumer <runtime> all <policy-file>\nconfig-asks-consumer <runtime> operator-forbidden <id>\nconfig-asks-consumer <runtime> still-answered");
        return;
    }
    assert!(a.len() >= 3, "usage: config-asks-consumer <runtime> <mode> [argument]");
    let machine = Machine::new(&a[1]);
    match a[2].as_str() {
        "all" => config_and_questions(&machine, &a[3]),
        "operator-forbidden" => {
            let operator = machine.resolve_asks_operator(vec![], abstraction_facade_native::Scope::Local).unwrap();
            let page = operator.list_questions(String::new(), 16).unwrap();
            assert!(page.outcome == "forbidden" && page.records.is_empty() && page.next.is_empty() && !page.complete);
            let decision = operator.answer_question(a[3].clone(), "refuse".into()).unwrap();
            assert!(decision.outcome == "forbidden" && decision.record.is_none());
            let retired = operator.retire_question(a[3].clone()).unwrap();
            assert!(retired.outcome == "forbidden" && retired.record.is_none());
            println!("PASS another program is refused list, answer and retire");
        }
        "still-answered" => {
            let questions = machine.resolve_asks_application(vec![], abstraction_facade_native::Scope::Local).unwrap();
            let observed = questions.observe("rust-answered".into(), 0).unwrap();
            assert!(observed.outcome == "answered" && observed.answer.unwrap().option == "once");
            println!("PASS refused operator left the answer unchanged");
        }
        other => panic!("unknown mode {other}"),
    }
}
