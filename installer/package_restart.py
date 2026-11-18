"""Reads a built app package's Property table and refuses one that could restart Windows by itself."""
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
