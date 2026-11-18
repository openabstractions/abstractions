@echo off
rem Builds engine-template.exe with MSVC: build.bat <vcvars64.bat> <output folder> [headers folder]
rem The headers folder holds the abstraction-identity, abstraction-inference,
rem abstraction-job and abstraction-rights repositories, each with its cpp folder.
rem The engine links the C++ runtime statically and needs no redistributable.
setlocal
if "%~2"=="" (
  echo usage: build.bat ^<vcvars64.bat^> ^<output folder^> [headers folder]
  exit /b 2
)
set "SOURCE=%~dp0"
set "FLAT=%~dp0..\..\..\openabstractions-flat"
if not "%~3"=="" set "FLAT=%~f3"
if not exist "%~2" mkdir "%~2" || exit /b 1
rem The engine's version is the one oa-engine.json gives, built in.
for /f "usebackq delims=" %%v in (`powershell -NoProfile -Command "(Get-Content -Raw '%SOURCE%..\manifest\oa-engine.json' | ConvertFrom-Json).version"`) do set "VERSION=%%v"
if "%VERSION%"=="" (
  echo build.bat: manifest\oa-engine.json gives no version
  exit /b 1
)
call "%~1" >nul || exit /b 1
cd /d "%~2" || exit /b 1
cl /nologo /std:c++17 /EHsc /W4 /O2 /MT /DNDEBUG /DENGINE_VERSION=\"%VERSION%\" ^
  /I "%FLAT%\abstraction-identity\cpp\include" /I "%FLAT%\abstraction-identity\cpp" ^
  /I "%FLAT%\abstraction-inference\cpp" /I "%FLAT%\abstraction-job\cpp" /I "%FLAT%\abstraction-rights\cpp" ^
  /Fe:engine-template.exe "%SOURCE%engine.cpp" || exit /b 1
del /q engine.obj 2>nul
rem The small model file of the build sits beside the program.
copy /y "%SOURCE%model\engine-template-words.txt" . >nul || exit /b 1
exit /b 0
