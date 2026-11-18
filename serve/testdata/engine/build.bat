@echo off
rem Builds engine-template.exe with MSVC:
rem build.bat <vcvars64.bat> <output folder> <openabstractions-flat folder>
rem The engine links the C++ runtime statically and needs no redistributable.
setlocal
if "%~3"=="" (
  echo usage: build.bat ^<vcvars64.bat^> ^<output folder^> ^<openabstractions-flat folder^>
  exit /b 2
)
set "SOURCE=%~dp0"
set "FLAT=%~f3"
if not exist "%~2" mkdir "%~2" || exit /b 1
call "%~1" >nul || exit /b 1
cd /d "%~2" || exit /b 1
cl /nologo /std:c++17 /EHsc /W4 /O2 /MT /DNDEBUG ^
  /I "%FLAT%\abstraction-identity\cpp\include" /I "%FLAT%\abstraction-identity\cpp" ^
  /I "%FLAT%\abstraction-inference\cpp" /I "%FLAT%\abstraction-job\cpp" /I "%FLAT%\abstraction-rights\cpp" ^
  /Fe:engine-template.exe "%SOURCE%engine.cpp" || exit /b 1
del /q engine.obj 2>nul
exit /b 0
