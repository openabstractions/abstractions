"""Reads a built app package's tables and refuses one that could restart Windows by itself, or one that would
close a running program or leave itself half updated."""
from pathlib import Path


def msi_property(msi, name):
    """The value of one row of the built MSI's Property table, or None."""
    import msilib  # noqa: PLC0415
    view = msilib.OpenDatabase(str(msi), msilib.MSIDBOPEN_READONLY).OpenView(
        "SELECT `Value` FROM `Property` WHERE `Property`='%s'" % name)
    view.Execute(None)
    try:
        row = view.Fetch()
    except msilib.MSIError:
        row = None
    value = row.GetString(1) if row else None
    view.Close()
    return value


def never_restarts_windows(msi):
    """Refuses a built package without REBOOT=ReallySuppress: its install, repair or removal could restart
    Windows itself (exit 1641). With the property a needed restart is reported as exit 3010."""
    value = msi_property(msi, 'REBOOT')
    if value != 'ReallySuppress':
        raise ValueError('%s sets REBOOT to %r; Windows Installer could restart Windows by itself' % (Path(msi).name, value))


def _rows(msi, query):
    import msilib  # noqa: PLC0415
    db = msilib.OpenDatabase(str(msi), msilib.MSIDBOPEN_READONLY)
    try:
        view = db.OpenView(query)
    except msilib.MSIError:
        return []
    view.Execute(None)
    rows = []
    while True:
        try:
            row = view.Fetch()
        except msilib.MSIError:
            row = None
        if not row:
            break
        rows.append(row)
    view.Close()
    return rows


# INSTALLLOGMODE_FILESINUSE | INSTALLLOGMODE_RMFILESINUSE: the embedded UI's message filter.
FILES_IN_USE_FILTER = 0x20 | 0x02000000


def moves_running_programs_aside(msi, steps):
    """Refuses a built app or engine package that would ask about, or close, the programs that run its files.

    Such a package sets MSIRESTARTMANAGERCONTROL=DisableShutdown: Restart Manager finds the holders and closes none,
    and Setup answers Windows Installer's files-in-use question for it with Ignore (bundle-actions); at full and
    basic UI, a double click or a basic caller, the package's own embedded UI gives that answer. Each step in
    steps, a DLL entry that moves a running program aside, is present and checked: a program that stays held fails
    the installation, and the rollback keeps the installed version in place of a file written only at the next
    restart."""
    name = Path(msi).name
    value = msi_property(msi, 'MSIRESTARTMANAGERCONTROL')
    if value != 'DisableShutdown':
        raise ValueError('%s sets MSIRESTARTMANAGERCONTROL to %r; Windows Installer would close the programs '
                         'that hold its files' % (name, value))
    actions = [(row.GetString(1), row.GetInteger(2), row.GetString(3))
               for row in _rows(msi, 'SELECT `Action`, `Type`, `Target` FROM `CustomAction`')]
    # The package answers Windows Installer's files-in-use questions itself at full and basic UI
    # (files_in_use.wxi): its embedded UI, with msidbEmbeddedHandlesBasic, receives those two
    # messages only.
    embedded = [(row.GetString(1), row.GetInteger(2), row.GetInteger(3))
                for row in _rows(msi, 'SELECT `MsiEmbeddedUI`, `Attributes`, `MessageFilter` FROM `MsiEmbeddedUI`')]
    if [(attributes, message_filter) for _, attributes, message_filter in embedded] != [(3, FILES_IN_USE_FILTER)]:
        raise ValueError('%s lacks the embedded files-in-use answer (files_in_use.wxi); a double click would ask to close '
                         'the programs that hold its files' % name)
    for step in steps:
        moving = [(action, kind) for action, kind, target in actions if target == step]
        if not moving:
            raise ValueError('%s lacks the %s step that moves a running program aside' % (name, step))
        ignored = [action for action, kind in moving if kind & 0x40]
        if ignored:
            raise ValueError('%s ignores the result of %s; a program that stays held would leave the package '
                             'half updated until the next restart' % (name, ', '.join(ignored)))
