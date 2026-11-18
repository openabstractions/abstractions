# Notes: an app that agents can read and change

Notes keeps short notes and lets you and any agent read, add and delete them
through OpenAbstractions. Copy it to give your own app commands that agents can
call.

The app tells OpenAbstractions three things:

- **Its state**: the notes, each with an id and its text.
- **Its commands**: `note.read` reads one note, `note.add` adds one and
  `note.delete` deletes one.
- **The class of each command**: read, edit and destroy. OpenAbstractions asks
  you before an agent edits or deletes a note.

`application-manifest.json` lists the commands and their classes, and
`main.go` serves them.

## Build it

You need Windows, an installed OpenAbstractions 0.9.1, Go 1.26 and the Windows
SDK, which gives you `rc.exe` and `cvtres.exe`. Run these commands in a
Developer PowerShell window, in this folder:

```powershell
rc /nologo /fo notes-app.res application.rc
cvtres /nologo /machine:x64 /out:oa_application_windows_amd64.syso notes-app.res
go build -o notes-app.exe .
Copy-Item "$env:ProgramFiles\OpenAbstractions\tools\abstraction_facade_appmodel.dll" .
```

`rc` and `cvtres` put the manifest into `notes-app.exe`. OpenAbstractions reads
the manifest from there. Notes serves its commands through
`abstraction_facade_appmodel.dll`, which it loads from its own folder.

## Run it

```powershell
.\notes-app.exe
```

The first time, OpenAbstractions asks you whether to allow Notes. Choose
Allow, then run `.\notes-app.exe` again. It prints `registered: notes-app`.

Notes then appears in the Panel's Apps page. OpenAbstractions starts it when
someone reads it, and it starts with one note.

## Call its commands from a terminal

```powershell
openabstractions applications commands notes-app
openabstractions applications call notes-app note.read '{"id":"1"}'
openabstractions applications call notes-app note.add '{"text":"Buy milk"}'
```

## Call its commands from an agent

Connect your agent to `openabstractions-mcp`, which is in the OpenAbstractions
tools folder. The agent finds Notes with these tools:

1. `oa_applications_list` lists the apps it may use.
2. `oa_applications_describe` with `application` set to `notes-app` shows the
   running instance and its notes.
3. `oa_applications_commands_list` lists the three commands.
4. `oa_applications_command_call` calls one, with the instance, the command as
   `tool`, its `arguments`, and for an edit or delete the `context` and its
   `expected_revision`.

Each change gives the notes a new revision. A change sent with an older
revision is refused, and the agent reads the notes again first.

## Make it yours

Change the `note` kind, the commands and their classes in `main.go`, and list
the same commands and classes in `application-manifest.json`. Run
`openabstractions app check notes-app.exe` to compare the two.
