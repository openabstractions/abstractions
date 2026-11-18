/*
 * package_actions.c: the custom actions of an engine package's installer
 * (adopters/engine-template/package.wxs, installer/engines/engine.wxs):
 * RefusePackageInUse, MovePackageAside, RestorePackageAside and DeletePackageAside from
 * helper_aside.h, built alone into a DLL. The core's Windows build compiles it
 * with a version resource (installer/package_actions.py) and installs the
 * signed DLL in its tools folder, where pack.py installer finds it. The
 * published kit carries this file and helper_aside.h in
 * adopters/engine-template/actions, and pack.py builds it there with
 *
 *   cl /nologo /W4 /WX /O1 /MT /LD /DOA_ASIDE_PACKAGE_ONLY package_actions.c /link /NOIMPLIB msi.lib
 *
 * PackageActionsVersion names the set of actions and their property data;
 * pack.py installer refuses a DLL whose number differs from its own.
 */
#define WIN32_LEAN_AND_MEAN
#define UNICODE
#define _UNICODE
#include <stdlib.h>
#include <string.h>
#include "helper_aside.h"

#define OA_PACKAGE_ACTIONS_VERSION 2

__declspec(dllexport) UINT __stdcall PackageActionsVersion(void)
{
    return OA_PACKAGE_ACTIONS_VERSION;
}
