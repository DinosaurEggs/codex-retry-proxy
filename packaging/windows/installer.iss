[Setup]
AppId=CodexRetryProxy
AppName=Codex Retry Proxy
AppVersion={#AppVersion}
AppPublisher=DinosaurEggs
AppPublisherURL=https://github.com/DinosaurEggs/codex-retry-proxy
DefaultDirName={localappdata}\Programs\Codex Retry Proxy
DefaultGroupName=Codex Retry Proxy
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
ArchitecturesAllowed={#AppArchitecture}
ArchitecturesInstallIn64BitMode={#AppArchitecture}
OutputDir={#OutputDir}
OutputBaseFilename=codex-retry-proxy-windows-{#AppArch}-setup
SetupIconFile={#IconPath}
UninstallDisplayIcon={app}\icon.ico
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
ChangesEnvironment=yes

[Tasks]
Name: "startmenu"; Description: "Create a Start Menu shortcut"
Name: "desktop"; Description: "Create a desktop shortcut"; Flags: unchecked
Name: "addpath"; Description: "Add to the current user's PATH"

[Files]
Source: "{#BinaryPath}"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#IconPath}"; DestDir: "{app}"; DestName: "icon.ico"; Flags: ignoreversion

[Icons]
Name: "{group}\Codex Retry Proxy"; Filename: "{app}\codex-retry-proxy.exe"; WorkingDir: "{app}"; IconFilename: "{app}\icon.ico"; Tasks: startmenu
Name: "{userdesktop}\Codex Retry Proxy"; Filename: "{app}\codex-retry-proxy.exe"; WorkingDir: "{app}"; IconFilename: "{app}\icon.ico"; Tasks: desktop

[InstallDelete]
Type: files; Name: "{group}\Codex Retry Proxy.lnk"; Tasks: not startmenu
Type: files; Name: "{userdesktop}\Codex Retry Proxy.lnk"; Tasks: not desktop

[Code]
const
    PathKey = 'Environment';
    AppKey = 'Software\DinosaurEggs\Codex Retry Proxy';

procedure RemoveManagedPath;
var
    Managed, Value: String;
    Entries: TStringList;
    Index: Integer;
begin
    if not RegQueryStringValue(HKCU, AppKey, 'ManagedPath', Managed) then
        Exit;

    if RegQueryStringValue(HKCU, PathKey, 'Path', Value) then
    begin
        Entries := TStringList.Create;
        try
            Entries.Delimiter := ';';
            Entries.StrictDelimiter := True;
            Entries.QuoteChar := #0;
            Entries.CaseSensitive := False;
            Entries.DelimitedText := Value;
            Index := Entries.IndexOf(Managed);
            if Index >= 0 then
            begin
                Entries.Delete(Index);
                if not RegWriteStringValue(HKCU, PathKey, 'Path', Entries.DelimitedText) then
                    RaiseException('Could not update the current user PATH.');
            end;
        finally
            Entries.Free;
        end;
    end;
    RegDeleteValue(HKCU, AppKey, 'ManagedPath');
    RegDeleteKeyIfEmpty(HKCU, AppKey);
end;

procedure AddManagedPath;
var
    Directory, Value, Managed: String;
    Entries: TStringList;
begin
    Directory := ExpandConstant('{app}');
    if RegQueryStringValue(HKCU, AppKey, 'ManagedPath', Managed) then
    begin
        if CompareText(Managed, Directory) <> 0 then
            RemoveManagedPath;
    end;

    Value := '';
    RegQueryStringValue(HKCU, PathKey, 'Path', Value);
    Entries := TStringList.Create;
    try
        Entries.Delimiter := ';';
        Entries.StrictDelimiter := True;
        Entries.QuoteChar := #0;
        Entries.CaseSensitive := False;
        Entries.DelimitedText := Value;
        if Entries.IndexOf(Directory) < 0 then
        begin
            Entries.Add(Directory);
            if not RegWriteStringValue(HKCU, PathKey, 'Path', Entries.DelimitedText) then
                RaiseException('Could not update the current user PATH.');
            if not RegWriteStringValue(HKCU, AppKey, 'ManagedPath', Directory) then
                RaiseException('Could not record the installed PATH entry.');
        end;
    finally
        Entries.Free;
    end;
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
    if CurStep = ssPostInstall then
    begin
        if WizardIsTaskSelected('addpath') then
            AddManagedPath
        else
            RemoveManagedPath;
    end;
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
begin
    if CurUninstallStep = usUninstall then
        RemoveManagedPath;
end;
