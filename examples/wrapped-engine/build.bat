@echo off
rem Builds wordprint.exe and wordprint-bridge.exe with MSVC:
rem   build.bat <vcvars64.bat> <output folder> <headers folder>
rem The headers folder holds the abstraction-identity, abstraction-inference,
rem abstraction-job and abstraction-rights repositories. VERSION is the
rem version your manifest\oa-engine.json gives.
setlocal
if "%~3"=="" (
  echo usage: build.bat ^<vcvars64.bat^> ^<output folder^> ^<headers folder^>
  exit /b 2
)
set "SOURCE=%~dp0"
set "HEADERS=%~f3"
set "VERSION=1.0.0"
if not exist "%~2" mkdir "%~2" || exit /b 1
call "%~1" >nul || exit /b 1
cd /d "%~2" || exit /b 1
set "FLAGS=/nologo /std:c++17 /EHsc /W4 /O2 /MT /DNDEBUG /DENGINE_VERSION=\"%VERSION%\""
cl %FLAGS% /Fe:wordprint.exe "%SOURCE%program\wordprint.cpp" || exit /b 1
cl %FLAGS% /I "%HEADERS%\abstraction-identity\cpp\include" /I "%HEADERS%\abstraction-identity\cpp" ^
  /I "%HEADERS%\abstraction-inference\cpp" /I "%HEADERS%\abstraction-job\cpp" /I "%HEADERS%\abstraction-rights\cpp" ^
  /Fe:wordprint-bridge.exe "%SOURCE%bridge\bridge.cpp" || exit /b 1
del /q *.obj 2>nul
copy /y "%SOURCE%program\wordprint-en.wpm" . >nul || exit /b 1
exit /b 0
