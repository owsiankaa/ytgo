@echo off
REM Dwuklik: instaluje Go (jesli brak) i buduje dist\YTMusicDL.exe
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0build-windows.ps1"
if errorlevel 1 (
  echo.
  echo Wystapil blad - przeczytaj komunikat powyzej.
)
echo.
pause
